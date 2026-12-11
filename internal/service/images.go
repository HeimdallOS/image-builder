// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"time"

	"go.uber.org/zap"

	"github.com/HeimdallOS/image-builder/recipe"
)

// Artefact is a built image in the object store.
type Artefact struct {
	// Key is the object store key of the file.
	Key string
	// FileName is the name the imager gave the file, such as
	// metal-amd64.iso.
	FileName string
	// SignatureKey is the object store key of the Sigstore bundle that
	// signs the file, or empty when signing is off.
	SignatureKey string
}

// BuildRecord describes how an artefact was built. It is stored next to
// the artefact as build.json, last, so its presence means the artefact is
// complete.
type BuildRecord struct {
	RecipeID        string   `json:"recipeID"`
	Version         string   `json:"version"`
	Kind            string   `json:"kind"`
	Arch            string   `json:"arch"`
	Platform        string   `json:"platform,omitempty"`
	Imager          string   `json:"imager"`
	SourceDateEpoch int64    `json:"sourceDateEpoch"`
	ExtensionImages []string `json:"extensionImages,omitempty"`
	File            string   `json:"file"`
	SHA256          string   `json:"sha256"`
	Signed          bool     `json:"signed"`
	// Installer is the digest of the installer image pushed to the
	// registry, for installer kinds.
	Installer string `json:"installer,omitempty"`
}

// ErrSecureBootDisabled is returned for a Secure Boot image when the
// service has no Secure Boot signing keys.
var ErrSecureBootDisabled = fmt.Errorf("%w: Secure Boot signing is not configured on this service", ErrInvalid)

// Image returns the artefact for the request, building it if it is not in
// the store. It returns ErrStillBuilding when ctx ends before the build
// does.
func (s *Service) Image(ctx context.Context, req Request) (*Artefact, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if req.SecureBoot() && !s.cfg.SecureBoot {
		return nil, ErrSecureBootDisabled
	}

	if art, err := s.cachedArtefact(ctx, req); err == nil {
		s.metrics.cacheHits.WithLabelValues(req.Kind).Inc()

		return art, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	r, err := s.Recipe(ctx, req.RecipeID)
	if err != nil {
		return nil, err
	}

	if err := s.shared(ctx, "image/"+req.String(), func(ctx context.Context) error {
		return s.build(ctx, req, r)
	}); err != nil {
		return nil, err
	}

	return s.cachedArtefact(ctx, req)
}

// Open returns the content of a stored file.
func (s *Service) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	rc, size, err := s.cfg.Store.Get(ctx, key)
	if err != nil {
		return nil, 0, fmt.Errorf("reading %s: %w", key, err)
	}

	return rc, size, nil
}

func (s *Service) cachedArtefact(ctx context.Context, req Request) (*Artefact, error) {
	record, err := s.buildRecord(ctx, req)
	if err != nil {
		return nil, err
	}

	art := &Artefact{Key: path.Join(req.storePrefix(), record.File), FileName: record.File}
	if record.Signed {
		art.SignatureKey = art.Key + ".bundle"
	}

	return art, nil
}

func (s *Service) buildRecord(ctx context.Context, req Request) (*BuildRecord, error) {
	key := path.Join(req.storePrefix(), "build.json")

	rc, _, err := s.cfg.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", key, err)
	}
	defer rc.Close()

	var record BuildRecord
	if err := json.NewDecoder(rc).Decode(&record); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", key, err)
	}

	return &record, nil
}

// build runs the imager for the request, signs the output and stores it.
func (s *Service) build(ctx context.Context, req Request, r *recipe.Recipe) error {
	plan, err := s.cfg.Catalog.Resolve(r, req.Version, req.Arch)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	imager, err := s.cfg.Imagers.Resolve(ctx, req.Version)
	if err != nil {
		return err
	}

	outDir, err := os.MkdirTemp(s.cfg.WorkDir, "build-")
	if err != nil {
		return fmt.Errorf("creating a build directory: %w", err)
	}
	defer os.RemoveAll(outDir)

	supported := req.supported(*plan)

	b := Build{
		ID:              newBuildID(),
		Imager:          imager.Image,
		Args:            append(append(req.imagerArgs(), supported.ImagerArgs()...), "--output=/out"),
		SourceDateEpoch: imager.SourceDateEpoch,
		SecureBoot:      req.SecureBoot(),
	}

	if err := s.run(ctx, req, b, outDir); err != nil {
		return err
	}

	record := &BuildRecord{
		RecipeID:        req.RecipeID,
		Version:         req.Version,
		Kind:            req.Kind,
		Arch:            req.Arch,
		Imager:          imager.Image,
		SourceDateEpoch: imager.SourceDateEpoch,
		ExtensionImages: plan.ExtensionImages,
	}

	if req.IsPart() {
		record.Platform = req.Platform
	}

	return s.publish(ctx, req, outDir, record)
}

// run waits for a free build slot and runs the imager.
func (s *Service) run(ctx context.Context, req Request, b Build, outDir string) error {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return fmt.Errorf("waiting for a free build slot for %s: %w", req, ctx.Err())
	}

	logger := s.cfg.Logger.With(zap.String("build", b.ID), zap.Stringer("request", req), zap.String("imager", b.Imager))
	logger.Info("build started")

	start := time.Now()
	err := s.cfg.Runner.Run(ctx, b, outDir)
	s.metrics.observeBuild(req.Kind, start, err)

	if err != nil {
		logger.Warn("build failed", zap.Error(err))

		return fmt.Errorf("building %s: %w", req, err)
	}

	logger.Info("build finished", zap.Duration("duration", time.Since(start)))

	return nil
}

// publish signs the single file in outDir, stores it with its signature,
// pushes installer images to the registry and writes the build record.
func (s *Service) publish(ctx context.Context, req Request, outDir string, record *BuildRecord) error {
	file, err := singleFile(outDir)
	if err != nil {
		return fmt.Errorf("reading the output of %s: %w", req, err)
	}

	record.File = filepath.Base(file)

	if record.SHA256, err = fileSHA256(file); err != nil {
		return err
	}

	prefix := req.storePrefix()

	if s.cfg.Signer != nil {
		if err := s.cfg.Signer.SignFile(ctx, file, file+".bundle"); err != nil {
			return fmt.Errorf("signing %s: %w", record.File, err)
		}

		if err := s.storeFile(ctx, path.Join(prefix, record.File+".bundle"), file+".bundle"); err != nil {
			return err
		}

		record.Signed = true
	}

	if err := s.storeFile(ctx, path.Join(prefix, record.File), file); err != nil {
		return err
	}

	if req.Kind == "installer" {
		if record.Installer, err = s.pushInstaller(ctx, req, file); err != nil {
			return err
		}
	}

	return s.storeRecord(ctx, path.Join(prefix, "build.json"), record)
}

func (s *Service) storeFile(ctx context.Context, key, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("opening %s: %w", file, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("reading the size of %s: %w", file, err)
	}

	if err := s.cfg.Store.Put(ctx, key, f, info.Size()); err != nil {
		return fmt.Errorf("storing %s: %w", key, err)
	}

	return nil
}

func (s *Service) storeRecord(ctx context.Context, key string, record *BuildRecord) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", key, err)
	}

	if err := s.cfg.Store.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return fmt.Errorf("storing %s: %w", key, err)
	}

	return nil
}

// singleFile returns the one regular file in dir. The imager writes
// exactly one file per run.
func singleFile(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("listing %s: %w", dir, err)
	}

	var files []string

	for _, e := range entries {
		if e.Type().IsRegular() {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}

	if len(files) != 1 {
		return "", fmt.Errorf("the imager wrote %d files, expected one", len(files))
	}

	return files[0], nil
}

func fileSHA256(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", fmt.Errorf("opening %s: %w", file, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hashing %s: %w", file, err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// newBuildID returns a random ID that is a valid Kubernetes name suffix.
func newBuildID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error

	return hex.EncodeToString(b)
}
