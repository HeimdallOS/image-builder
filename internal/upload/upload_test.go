// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package upload_test

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/HeimdallOS/image-builder/internal/upload"
)

func newServer(t *testing.T, r *upload.Receiver) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.Handle("PUT /uploads/{build}", r)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv
}

func TestSendDeliversTheFilesOfTheBuild(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "metal-amd64.iso"), []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := upload.NewReceiver()
	done := r.Expect("b1", "secret", dst)
	srv := newServer(t, r)

	if err := upload.Send(context.Background(), srv.URL+"/uploads/b1", "secret", src); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if data, err := os.ReadFile(filepath.Join(dst, "metal-amd64.iso")); err != nil || string(data) != "iso" {
		t.Errorf("received file = %q, %v", data, err)
	}
}

func TestReceiverRefusesAWrongTokenAndASecondUpload(t *testing.T) {
	r := upload.NewReceiver()
	r.Expect("b1", "secret", t.TempDir())
	srv := newServer(t, r)
	src := t.TempDir()

	if err := upload.Send(context.Background(), srv.URL+"/uploads/b1", "guess", src); err == nil {
		t.Error("an upload with a wrong token was accepted")
	}

	if err := upload.Send(context.Background(), srv.URL+"/uploads/b1", "secret", src); err != nil {
		t.Fatalf("the first upload with the right token failed: %v", err)
	}

	if err := upload.Send(context.Background(), srv.URL+"/uploads/b1", "secret", src); err == nil {
		t.Error("a second upload for the same build was accepted")
	}
}

func TestReceiverRefusesFilesOutsideTheBuildDirectory(t *testing.T) {
	for _, name := range []string{"../escape", "/etc/passwd", "dir/file"} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer

			tw := tar.NewWriter(&buf)
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: 1, Mode: 0o644}); err != nil {
				t.Fatal(err)
			}

			if _, err := tw.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}

			tw.Close()

			r := upload.NewReceiver()
			done := r.Expect("b1", "secret", t.TempDir())
			srv := newServer(t, r)

			req, err := http.NewRequest(http.MethodPut, srv.URL+"/uploads/b1", &buf)
			if err != nil {
				t.Fatal(err)
			}

			req.Header.Set("Authorization", "Bearer secret")

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()

			if resp.StatusCode != http.StatusBadRequest || <-done == nil {
				t.Errorf("upload of %q = %d, want 400 and a failed build", name, resp.StatusCode)
			}
		})
	}
}
