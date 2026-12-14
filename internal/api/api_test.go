// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"go.uber.org/zap"

	"github.com/HeimdallOS/image-builder/internal/api"
	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/oci"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/internal/store"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

const (
	version   = "v1.15.0"
	digestA   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	iscsi     = "extensions: [iscsi-tools]\n"
	testImage = "example.com/heimdallos/imager@" + digestA
)

const testCatalog = `
extensions:
  - name: iscsi-tools
    images:
      - since: v1.15.0-0
        image: example.com/iscsi-tools:v1@` + digestA + `
`

// fakeRunner stands in for the imager. It writes a file named like the
// imager's output, or an image tarball for the installer, and counts runs.
type fakeRunner struct {
	runs    atomic.Int32
	mu      sync.Mutex
	builds  []service.Build
	release chan struct{}
	fail    string
}

func (f *fakeRunner) Run(ctx context.Context, b service.Build, outDir string) error {
	f.runs.Add(1)
	f.mu.Lock()
	f.builds = append(f.builds, b)
	f.mu.Unlock()

	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	if f.fail != "" {
		return &buildError{f.fail}
	}

	return writeOutput(b.Args, outDir)
}

type buildError struct{ msg string }

func (e *buildError) Error() string { return e.msg }

func writeOutput(args []string, outDir string) error {
	switch {
	case args[0] == "installer":
		img, err := installerImage()
		if err != nil {
			return err
		}

		return tarball.WriteToFile(filepath.Join(outDir, "installer-amd64.tar"), name.MustParseReference("installer:x"), img)
	case slices.Contains(args, "--output-kind=cmdline"):
		return os.WriteFile(filepath.Join(outDir, "cmdline-metal-amd64"), []byte("talos.platform=metal console=tty0\n"), 0o644)
	default:
		return os.WriteFile(filepath.Join(outDir, args[0]+"-amd64.img"), []byte("image "+strings.Join(args, " ")), 0o644)
	}
}

// installerImage returns a random image with the platform that the imager
// sets on a real installer.
func installerImage() (v1.Image, error) {
	img, err := random.Image(1024, 1)
	if err != nil {
		return nil, err
	}

	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}

	cfg.OS, cfg.Architecture = "linux", "amd64"

	return mutate.ConfigFile(img, cfg)
}

type fakeImagers struct{}

func (fakeImagers) Resolve(_ context.Context, v string) (service.Imager, error) {
	if v != version {
		return service.Imager{}, &notFound{v}
	}

	return service.Imager{Image: testImage, SourceDateEpoch: 1700000000}, nil
}

type notFound struct{ version string }

func (e *notFound) Error() string { return "no imager for " + e.version }
func (e *notFound) Unwrap() error { return service.ErrNotFound }

// fakeSigner writes a fixed bundle and records the images it signed.
type fakeSigner struct {
	mu     sync.Mutex
	images []string
}

func (s *fakeSigner) SignFile(_ context.Context, _, bundlePath string) error {
	return os.WriteFile(bundlePath, []byte(`{"bundle":true}`), 0o644)
}

func (s *fakeSigner) SignImage(_ context.Context, ref string) error {
	s.mu.Lock()
	s.images = append(s.images, ref)
	s.mu.Unlock()

	return nil
}

type env struct {
	server *httptest.Server
	runner *fakeRunner
	signer *fakeSigner
}

func newEnv(t *testing.T, runner *fakeRunner, requestWait time.Duration) *env {
	t.Helper()

	cat, err := catalog.Load([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}

	dir, err := store.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	backing := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(backing.Close)

	repo, err := oci.NewRepository(strings.TrimPrefix(backing.URL, "http://")+"/images/installer", true)
	if err != nil {
		t.Fatal(err)
	}

	signer := &fakeSigner{}
	svc := service.New(service.Config{
		Catalog:             cat,
		Store:               dir,
		Registry:            repo,
		Imagers:             fakeImagers{},
		Runner:              runner,
		Signer:              signer,
		Logger:              zap.NewNop(),
		InstallerArches:     []string{"amd64"},
		MaxConcurrentBuilds: 1,
		BuildTimeout:        time.Minute,
		WorkDir:             t.TempDir(),
	})
	t.Cleanup(svc.Close)

	apiServer := api.NewServer(svc, repo, zap.NewNop(), requestWait, "").WithSchematics(factory.NewLayer(dir, svc, cat))
	server := httptest.NewServer(apiServer.Handler())
	t.Cleanup(server.Close)

	return &env{server: server, runner: runner, signer: signer}
}

func (e *env) postRecipe(t *testing.T, doc string) (int, map[string]string) {
	t.Helper()

	resp, err := http.Post(e.server.URL+"/recipes", "application/yaml", strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, body
}

func (e *env) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()

	resp, err := http.Get(e.server.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp, string(data)
}

func mustPost(t *testing.T, e *env, doc string) string {
	t.Helper()

	status, body := e.postRecipe(t, doc)
	if status != http.StatusCreated {
		t.Fatalf("POST /recipes = %d %v", status, body)
	}

	return body["id"]
}

func TestPostingARecipeReturnsItsID(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)

	first := mustPost(t, e, iscsi)
	second := mustPost(t, e, "# the same recipe, written differently\nextensions: [iscsi-tools, iscsi-tools]")

	if first != second {
		t.Errorf("the same recipe got two IDs: %s and %s", first, second)
	}

	resp, body := e.get(t, "/recipes/"+first)
	if resp.StatusCode != http.StatusOK || body != `{"extensions":["iscsi-tools"]}` {
		t.Errorf("GET /recipes/%s = %d %s", first, resp.StatusCode, body)
	}
}

func TestPostingARecipeWithAnUnknownExtensionNamesTheKnownOnes(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)

	status, body := e.postRecipe(t, "extensions: [drbd]")
	if status != http.StatusBadRequest || !strings.Contains(body["error"], "known extensions: iscsi-tools") {
		t.Errorf("POST /recipes = %d %v, want 400 naming iscsi-tools", status, body)
	}
}

func TestAnImageIsBuiltOnceAndThenServedFromTheCache(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	id := mustPost(t, e, iscsi)

	for range 2 {
		resp, body := e.get(t, "/image/"+id+"/"+version+"/iso")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET image = %d %s", resp.StatusCode, body)
		}

		if !strings.Contains(body, "--system-extension-image=example.com/iscsi-tools:v1@"+digestA) {
			t.Errorf("the imager did not get the extension from the catalog: %s", body)
		}

		if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="iso-amd64.img"` {
			t.Errorf("Content-Disposition = %q", got)
		}
	}

	if runs := e.runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times, want 1", runs)
	}

	b := e.runner.builds[0]
	if b.Imager != testImage || b.SourceDateEpoch != 1700000000 || !slices.Contains(b.Args, "--output=/out") {
		t.Errorf("build = %+v, want the pinned imager, its epoch and /out", b)
	}
}

func TestConcurrentRequestsShareOneBuild(t *testing.T) {
	runner := &fakeRunner{release: make(chan struct{})}
	e := newEnv(t, runner, time.Minute)
	id := mustPost(t, e, iscsi)

	var wg sync.WaitGroup

	for range 3 {
		wg.Go(func() { e.get(t, "/image/"+id+"/"+version+"/metal") })
	}

	waitFor(t, func() bool { return runner.runs.Load() == 1 })
	close(runner.release)
	wg.Wait()

	if runs := runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times for three requests, want 1", runs)
	}
}

func TestASlowBuildAnswersAcceptedAndKeepsRunning(t *testing.T) {
	runner := &fakeRunner{release: make(chan struct{})}
	e := newEnv(t, runner, 50*time.Millisecond)
	id := mustPost(t, e, iscsi)

	resp, _ := e.get(t, "/image/"+id+"/"+version+"/iso")
	if resp.StatusCode != http.StatusAccepted || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("GET image during the build = %d, Retry-After %q; want 202 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	close(runner.release)

	waitFor(t, func() bool {
		resp, _ := e.get(t, "/image/"+id+"/"+version+"/iso")

		return resp.StatusCode == http.StatusOK
	})

	if runs := runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times, want 1", runs)
	}
}

func TestImageRequestsAreRejectedWithAReason(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		status int
		want   string
	}{
		{name: "an unknown recipe asks to post it first", path: "/image/{id-other}/" + version + "/iso", status: http.StatusNotFound, want: "POST it to /recipes first"},
		{name: "a version without an imager is not found", path: "/image/{id}/v9.9.9/iso", status: http.StatusNotFound, want: "no imager for v9.9.9"},
		{name: "an unknown kind lists the known kinds", path: "/image/{id}/" + version + "/floppy", status: http.StatusBadRequest, want: "is unknown; use one of iso, secureboot-iso"},
		{name: "Secure Boot is off by default", path: "/image/{id}/" + version + "/secureboot-iso", status: http.StatusBadRequest, want: "Secure Boot signing is not configured"},
		{name: "an unknown architecture is rejected", path: "/image/{id}/" + version + "/iso?arch=riscv64", status: http.StatusBadRequest, want: "is unknown; use amd64 or arm64"},
	}

	e := newEnv(t, &fakeRunner{}, time.Minute)
	id := mustPost(t, e, iscsi)
	other := strings.Repeat("0", 64)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := strings.NewReplacer("{id}", id, "{id-other}", other).Replace(tt.path)

			resp, body := e.get(t, path)
			if resp.StatusCode != tt.status || !strings.Contains(body, tt.want) {
				t.Errorf("GET %s = %d %s, want %d containing %q", path, resp.StatusCode, body, tt.status, tt.want)
			}
		})
	}
}

func TestAFailedBuildReportsTheImagerError(t *testing.T) {
	e := newEnv(t, &fakeRunner{fail: "extension iscsi-tools is not compatible"}, time.Minute)
	id := mustPost(t, e, iscsi)

	resp, body := e.get(t, "/image/"+id+"/"+version+"/iso")
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "extension iscsi-tools is not compatible") {
		t.Errorf("GET image = %d %s, want 500 with the imager error", resp.StatusCode, body)
	}
}

func TestTheSignatureBundleIsServedNextToTheImage(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	id := mustPost(t, e, iscsi)

	resp, body := e.get(t, "/image/"+id+"/"+version+"/iso.bundle")
	if resp.StatusCode != http.StatusOK || body != `{"bundle":true}` {
		t.Errorf("GET bundle = %d %s", resp.StatusCode, body)
	}
}

func TestPXEScriptBootsTheKernelAndInitramfsOfTheRecipe(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	id := mustPost(t, e, iscsi)

	resp, body := e.get(t, "/pxe/"+id+"/"+version)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET pxe = %d %s", resp.StatusCode, body)
	}

	base := e.server.URL + "/image/" + id + "/" + version
	want := "#!ipxe\n" +
		"kernel " + base + "/kernel?arch=amd64&platform=metal initrd=initramfs.xz talos.platform=metal console=tty0\n" +
		"initrd --name initramfs.xz " + base + "/initramfs?arch=amd64&platform=metal\n" +
		"boot\n"

	if body != want {
		t.Errorf("iPXE script =\n%s\nwant\n%s", body, want)
	}
}

func TestInstallerIsServedAsARegistryImage(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	id := mustPost(t, e, iscsi)

	host := strings.TrimPrefix(e.server.URL, "http://")
	ref, err := name.ParseReference(host+"/installer/"+id+":"+version, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}

	img, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		t.Fatalf("pulling %s: %v", ref, err)
	}

	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}

	for _, layer := range layers {
		rc, err := layer.Compressed()
		if err != nil {
			t.Fatalf("reading a layer through the endpoint: %v", err)
		}

		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatalf("reading a layer through the endpoint: %v", err)
		}

		rc.Close()
	}

	if len(e.signer.images) != 2 {
		t.Errorf("signed images %v, want the installer and its index", e.signer.images)
	}

	if _, err := remote.Image(ref); err != nil {
		t.Errorf("pulling the cached installer again: %v", err)
	}

	if runs := e.runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times, want 1", runs)
	}
}

func TestRegistryEndpointIsReadOnly(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)

	resp, _ := e.get(t, "/v2/")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Errorf("GET /v2/ = %d", resp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodPut, e.server.URL+"/v2/installer/x/manifests/v1.15.0", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}

	put, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	put.Body.Close()

	if put.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT manifest = %d, want 405", put.StatusCode)
	}

	notVersion, body := e.get(t, "/v2/installer/"+strings.Repeat("0", 64)+"/manifests/latest")
	if notVersion.StatusCode != http.StatusNotFound || !strings.Contains(body, "MANIFEST_UNKNOWN") {
		t.Errorf("GET manifest latest = %d %s, want 404 MANIFEST_UNKNOWN", notVersion.StatusCode, body)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 10s")
		}

		time.Sleep(10 * time.Millisecond)
	}
}
