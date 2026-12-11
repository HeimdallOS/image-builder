// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package store keeps recipes and image files in a directory or in an
// S3-compatible object store.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// Dir stores objects as files under a directory. It suits a single
// instance with a local disk; Kubernetes deployments with more than one
// node use S3.
type Dir struct {
	root string
}

// NewDir returns a store rooted at dir, creating it if needed.
func NewDir(dir string) (*Dir, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating store directory %s: %w", dir, err)
	}

	return &Dir{root: dir}, nil
}

func (d *Dir) path(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(key))
	if filepath.IsAbs(clean) || clean == "." || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("object key %q leaves the store directory", key)
	}

	return filepath.Join(d.root, clean), nil
}

// Get opens an object. The error wraps service.ErrNotFound when it does
// not exist.
func (d *Dir) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, 0, err
	}

	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, fmt.Errorf("object %s: %w", key, service.ErrNotFound)
	}

	if err != nil {
		return nil, 0, fmt.Errorf("opening object %s: %w", key, err)
	}

	info, err := f.Stat()
	if err != nil {
		f.Close()

		return nil, 0, fmt.Errorf("reading the size of object %s: %w", key, err)
	}

	return f, info.Size(), nil
}

// Put writes an object atomically: readers see either the old content or
// the new one, never a partial file.
func (d *Dir) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("creating the directory of object %s: %w", key, err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return fmt.Errorf("creating object %s: %w", key, err)
	}
	defer os.Remove(tmp.Name())

	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()

		return fmt.Errorf("writing object %s: %w", key, err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing object %s: %w", key, err)
	}

	if err := os.Rename(tmp.Name(), p); err != nil {
		return fmt.Errorf("committing object %s: %w", key, err)
	}

	return nil
}
