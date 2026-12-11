// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package upload moves the output of a build Job back to the service.
//
// A build Job runs third-party extension images inside the imager, so it
// holds no credentials for the object store or the registry. Its last
// container sends the output directory as a tar stream to the service,
// which accepts it only with the token it generated for that build.
package upload

import (
	"archive/tar"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// MaxSize bounds one upload. The largest images, raw disk images for cloud
// platforms, are a few gigabytes.
const MaxSize = 16 << 30

// Receiver accepts uploads for the builds it expects.
type Receiver struct {
	mu       sync.Mutex
	expected map[string]*expectation
}

type expectation struct {
	token string
	dir   string
	done  chan error
}

// NewReceiver returns a receiver that expects no builds.
func NewReceiver() *Receiver {
	return &Receiver{expected: map[string]*expectation{}}
}

// Expect registers a build. The returned channel receives the result of
// its upload once: nil when the files are in dir.
func (r *Receiver) Expect(buildID, token, dir string) <-chan error {
	done := make(chan error, 1)

	r.mu.Lock()
	r.expected[buildID] = &expectation{token: token, dir: dir, done: done}
	r.mu.Unlock()

	return done
}

// Forget removes a build, so a late upload for it is refused.
func (r *Receiver) Forget(buildID string) {
	r.mu.Lock()
	delete(r.expected, buildID)
	r.mu.Unlock()
}

// claim returns the expectation of the build if the token matches, and
// removes it, so that each build accepts one upload.
func (r *Receiver) claim(buildID, token string) *expectation {
	r.mu.Lock()
	defer r.mu.Unlock()

	e, ok := r.expected[buildID]
	if !ok || subtle.ConstantTimeCompare([]byte(e.token), []byte(token)) != 1 {
		return nil
	}

	delete(r.expected, buildID)

	return e
}

// ServeHTTP handles PUT /uploads/{build}.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")

	e := r.claim(req.PathValue("build"), token)
	if e == nil {
		http.Error(w, "no build with this ID expects an upload with this token", http.StatusForbidden)

		return
	}

	err := extract(http.MaxBytesReader(w, req.Body, MaxSize), e.dir)
	e.done <- err

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// extract writes the regular files of a tar stream into dir. It accepts
// only plain file names, so an upload cannot write outside dir.
func extract(r io.Reader, dir string) error {
	tr := tar.NewReader(r)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("reading upload: %w", err)
		}

		if hdr.Typeflag != tar.TypeReg || hdr.Name != filepath.Base(hdr.Name) || hdr.Name == ".." {
			return fmt.Errorf("upload entry %q is not a plain file name", hdr.Name)
		}

		if err := writeFile(filepath.Join(dir, hdr.Name), tr); err != nil {
			return err
		}
	}
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("creating %s: %w", path, err)
	}

	if _, err := io.Copy(f, r); err != nil {
		f.Close()

		return fmt.Errorf("writing %s: %w", path, err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	return nil
}
