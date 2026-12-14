// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// iscsiSchematic is the schematic that translates to the recipe iscsi.
const iscsiSchematic = "customization:\n  systemExtensions:\n    officialExtensions: [siderolabs/iscsi-tools]\n"

// iscsiSchematicID is what factory.talos.dev returned for iscsiSchematic
// on 2026-12-14.
const iscsiSchematicID = "c9078f9419961640c712a8bf2bb9174933dfcf1da383fd8ea2b7dc21493f8bac"

type schematicResponse struct {
	ID        string `json:"id"`
	Schematic string `json:"schematic"`
	RecipeID  string `json:"recipeID"`
	Error     string `json:"error"`
}

func (e *env) postSchematic(t *testing.T, doc string) (int, schematicResponse) {
	t.Helper()

	resp, err := http.Post(e.server.URL+"/schematics", "application/yaml", strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var body schematicResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, body
}

func mustPostSchematic(t *testing.T, e *env) schematicResponse {
	t.Helper()

	status, body := e.postSchematic(t, iscsiSchematic)
	if status != http.StatusCreated {
		t.Fatalf("POST /schematics = %d %+v", status, body)
	}

	return body
}

func TestPostingASchematicReturnsTheImageFactoryIDAndTheRecipe(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)

	got := mustPostSchematic(t, e)
	if got.ID != iscsiSchematicID {
		t.Errorf("schematic ID %s, the Image Factory returns %s", got.ID, iscsiSchematicID)
	}

	if want := mustPost(t, e, iscsi); got.RecipeID != want {
		t.Errorf("recipe ID %s, want %s, the ID of the same recipe posted to /recipes", got.RecipeID, want)
	}

	resp, body := e.get(t, "/schematics/"+got.ID)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/yaml" || body != got.Schematic {
		t.Errorf("GET /schematics/<id> = %d %s %q, want the canonical YAML", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	_, body = e.get(t, "/schematics/"+got.ID+"/recipe")
	wantMapping := `{"recipe":{"extensions":["iscsi-tools"]},"recipeID":"` + got.RecipeID + `","schematicID":"` + got.ID + `"}` + "\n"
	if body != wantMapping {
		t.Errorf("GET /schematics/<id>/recipe = %s, want %s", body, wantMapping)
	}

	_, body = e.get(t, "/recipes/"+got.RecipeID+"/schematics")
	if want := `{"recipeID":"` + got.RecipeID + `","schematics":["` + got.ID + `"]}` + "\n"; body != want {
		t.Errorf("GET /recipes/<id>/schematics = %s, want %s", body, want)
	}
}

func TestASchematicWithAnExtensionOutsideTheCatalogIsRejected(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)

	status, body := e.postSchematic(t, "customization: {systemExtensions: {officialExtensions: [siderolabs/nvidia-open-gpu-kernel-modules-lts]}}")
	if status != http.StatusBadRequest || !strings.Contains(body.Error, "has no HeimdallOS build") || !strings.Contains(body.Error, "siderolabs/iscsi-tools") {
		t.Errorf("POST /schematics = %d %q, want 400 naming the extension and the catalog", status, body.Error)
	}
}

func TestAnImageFactoryPathBuildsTheImageOfTheRecipe(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	s := mustPostSchematic(t, e)

	resp, _ := e.get(t, "/image/"+s.ID+"/"+version+"/metal-amd64.iso")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET metal-amd64.iso = %d", resp.StatusCode)
	}

	if cd := resp.Header.Get("Content-Disposition"); cd != `attachment; filename="metal-amd64.iso"` {
		t.Errorf("Content-Disposition %q, want the Image Factory file name", cd)
	}

	// The version without its v, as the Image Factory accepts it, names
	// the same image; the recipe path serves it from the cache too.
	for _, path := range []string{"/image/" + s.ID + "/1.15.0/metal-amd64.iso", "/image/" + s.RecipeID + "/" + version + "/iso"} {
		if resp, body := e.get(t, path); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, resp.StatusCode, body)
		}
	}

	if runs := e.runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times, want 1", runs)
	}
}

func TestUnsupportedImageFactoryPathsAnswerWithTheAlternative(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	s := mustPostSchematic(t, e)

	for path, message := range map[string]string{
		"aws-amd64.iso":        "use metal-amd64.iso",
		"metal-amd64.raw.xz":   "the imager builds metal disk images as metal-amd64.img",
		"talosctl-linux-amd64": "it serves kernel-<arch>",
	} {
		resp, body := e.get(t, "/image/"+s.ID+"/"+version+"/"+path)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, message) {
			t.Errorf("GET %s = %d %s, want 400 with %q", path, resp.StatusCode, body, message)
		}
	}
}

func TestImageFactoryNetworkBootPathServesAnIPXEScript(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	s := mustPostSchematic(t, e)

	resp, body := e.get(t, "/pxe/"+s.ID+"/"+version+"/metal-amd64")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET pxe = %d %s", resp.StatusCode, body)
	}

	base := e.server.URL + "/image/" + s.ID + "/" + version
	want := "#!ipxe\n" +
		"kernel " + base + "/kernel-amd64 initrd=initramfs.xz talos.platform=metal console=tty0\n" +
		"initrd --name initramfs.xz " + base + "/initramfs-amd64.xz\n" +
		"boot\n"

	if body != want {
		t.Errorf("iPXE script =\n%s\nwant\n%s", body, want)
	}

	for _, path := range []string{"/kernel-amd64", "/initramfs-amd64.xz"} {
		if resp, body := e.get(t, "/image/"+s.ID+"/"+version+path); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, resp.StatusCode, body)
		}
	}
}

func TestTheInstallerIsServedUnderTheSchematicID(t *testing.T) {
	e := newEnv(t, &fakeRunner{}, time.Minute)
	s := mustPostSchematic(t, e)
	host := strings.TrimPrefix(e.server.URL, "http://")

	for _, repo := range []string{"installer", "metal-installer"} {
		ref, err := name.ParseReference(host+"/"+repo+"/"+s.ID+":"+version, name.Insecure)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"})); err != nil {
			t.Errorf("pulling %s: %v", ref, err)
		}
	}

	if runs := e.runner.runs.Load(); runs != 1 {
		t.Errorf("the imager ran %d times, want 1", runs)
	}

	for repo, message := range map[string]string{
		"aws-installer":              "installers for the aws platform are not built",
		"metal-installer-secureboot": "Secure Boot installers",
	} {
		resp, body := e.get(t, "/v2/"+repo+"/"+s.ID+"/manifests/"+version)
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, message) {
			t.Errorf("GET %s manifest = %d %s, want 404 with %q", repo, resp.StatusCode, body, message)
		}
	}

	resp, body := e.get(t, "/v2/metal-installer/"+s.ID+"/manifests/latest")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "name a HeimdallOS version") {
		t.Errorf("GET manifest latest = %d %s", resp.StatusCode, body)
	}
}
