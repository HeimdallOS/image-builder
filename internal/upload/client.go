// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package upload

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// Send uploads the regular files of dir to url as a tar stream.
func Send(ctx context.Context, url, token, dir string) error {
	pr, pw := io.Pipe()

	go func() {
		pw.CloseWithError(writeTar(pw, dir))
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, pr)
	if err != nil {
		return fmt.Errorf("creating upload request for %s: %w", url, err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-tar")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("uploading %s to %s: %w", dir, url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096)) // only for the error message

		return fmt.Errorf("uploading %s to %s: %s: %s", dir, url, resp.Status, body)
	}

	return nil
}

func writeTar(w io.Writer, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("listing %s: %w", dir, err)
	}

	tw := tar.NewWriter(w)

	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}

		if err := addFile(tw, filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("finishing the tar stream: %w", err)
	}

	return nil
}

func addFile(tw *tar.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}

	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: info.Name(), Size: info.Size(), Mode: 0o644, ModTime: info.ModTime()}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("writing the tar header of %s: %w", path, err)
	}

	if _, err := io.Copy(tw, f); err != nil {
		return fmt.Errorf("writing %s to the tar stream: %w", path, err)
	}

	return nil
}
