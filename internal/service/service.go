// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package service stores image recipes and builds, signs and caches the
// images made from them.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

// ErrNotFound is returned, wrapped, when a recipe or an artefact does not
// exist. The API answers it with 404.
var ErrNotFound = errors.New("not found")

// ErrInvalid is returned, wrapped, when a request is malformed or names
// something the service cannot build. The API answers it with 400.
var ErrInvalid = errors.New("invalid request")

// ErrStillBuilding is returned when a build did not finish within the time
// a request is willing to wait. The build goes on; the API answers 202.
var ErrStillBuilding = errors.New("the image is still being built")

// Store keeps recipes and file artefacts. Get returns an error wrapping
// ErrNotFound for a missing key.
type Store interface {
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Put(ctx context.Context, key string, r io.Reader, size int64) error
}

// Registry is the OCI registry that holds installer images.
type Registry interface {
	// PushTarball pushes an image tarball written by the imager under a
	// tag of the installer repository and returns the manifest digest.
	PushTarball(ctx context.Context, tarball, tag string) (string, error)
	// PushIndex pushes an image index of the given per-architecture tags
	// under a tag and returns its digest.
	PushIndex(ctx context.Context, tag string, manifestTags []string) (string, error)
	// Digest returns the digest of a tag, or an error wrapping ErrNotFound.
	Digest(ctx context.Context, tag string) (string, error)
	// Reference returns the full reference of a tag or digest in the
	// installer repository, for signing.
	Reference(tagOrDigest string) string
}

// Imagers finds the imager image of a HeimdallOS version.
type Imagers interface {
	// Resolve returns the imager image pinned by digest and the value of
	// SOURCE_DATE_EPOCH for builds with it, or an error wrapping
	// ErrNotFound if the version has no imager.
	Resolve(ctx context.Context, version string) (Imager, error)
}

// Imager is an imager image pinned by digest.
type Imager struct {
	Image           string
	SourceDateEpoch int64
}

// Runner runs the imager and leaves its output in a local directory.
type Runner interface {
	Run(ctx context.Context, build Build, outDir string) error
}

// Build is one run of the imager.
type Build struct {
	// ID is unique for the run and safe to use in Kubernetes names.
	ID              string
	Imager          string
	Args            []string
	SourceDateEpoch int64
	SecureBoot      bool
}

// Signer signs artefacts with cosign.
type Signer interface {
	// SignFile writes a Sigstore bundle with the signature of the file to
	// bundlePath.
	SignFile(ctx context.Context, path, bundlePath string) error
	// SignImage signs an image reference that is pinned by digest and
	// stores the signature in its registry.
	SignImage(ctx context.Context, ref string) error
}

// Config holds the settings of the service.
type Config struct {
	Catalog  *catalog.Catalog
	Store    Store
	Registry Registry
	Imagers  Imagers
	Runner   Runner
	Signer   Signer
	Logger   *zap.Logger

	// InstallerArches are the architectures in an installer index.
	InstallerArches []string
	// MaxConcurrentBuilds limits the imager runs at one time.
	MaxConcurrentBuilds int
	// BuildTimeout bounds one imager run, including the time in the queue.
	BuildTimeout time.Duration
	// SecureBoot is true when the runner has Secure Boot signing keys.
	SecureBoot bool
	// WorkDir holds the output of builds until it is stored.
	WorkDir string
}

// Service stores recipes and builds images from them. Builds of the same
// artefact are shared, and a build goes on when the request that started
// it gives up waiting.
type Service struct {
	cfg     Config
	slots   chan struct{}
	metrics *metrics

	// ctx is cancelled by Close and bounds every build.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	inflight map[string]*flight
}

// New creates a service. Close stops its builds.
func New(cfg Config) *Service {
	ctx, cancel := context.WithCancel(context.Background())

	return &Service{
		cfg:      cfg,
		slots:    make(chan struct{}, max(cfg.MaxConcurrentBuilds, 1)),
		metrics:  newMetrics(),
		ctx:      ctx,
		cancel:   cancel,
		inflight: map[string]*flight{},
	}
}

// Close cancels the running builds and waits for them to stop.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// Catalog returns the catalog that the service resolves recipes with.
func (s *Service) Catalog() *catalog.Catalog {
	return s.cfg.Catalog
}

func recipeKey(id string) string {
	return "recipes/" + id + ".json"
}

// SaveRecipe parses a recipe, checks that the catalog knows everything it
// names, stores its canonical form and returns its ID.
func (s *Service) SaveRecipe(ctx context.Context, data []byte) (string, error) {
	r, err := recipe.Parse(data)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err := s.cfg.Catalog.Check(r); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	id := r.ID()
	canonical := r.CanonicalJSON()

	if err := s.cfg.Store.Put(ctx, recipeKey(id), bytes.NewReader(canonical), int64(len(canonical))); err != nil {
		return "", fmt.Errorf("storing recipe %s: %w", id, err)
	}

	return id, nil
}

// Recipe returns a stored recipe.
func (s *Service) Recipe(ctx context.Context, id string) (*recipe.Recipe, error) {
	if err := recipe.ValidateID(id); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	rc, _, err := s.cfg.Store.Get(ctx, recipeKey(id))
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("recipe %s is not stored; POST it to /recipes first: %w", id, ErrNotFound)
	}

	if err != nil {
		return nil, fmt.Errorf("reading recipe %s: %w", id, err)
	}

	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, recipe.MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading recipe %s: %w", id, err)
	}

	r, err := recipe.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parsing stored recipe %s: %w", id, err)
	}

	return r, nil
}
