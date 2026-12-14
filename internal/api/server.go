// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package api serves the HTTP API of image-builder: recipes, images, iPXE
// scripts and the read-only OCI endpoint for installer images.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/HeimdallOS/image-builder/internal/oci"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/recipe"
)

// retryAfter is the delay a client is asked to wait when its image is
// still being built.
const retryAfter = 30 * time.Second

// Builder is what the API needs from the service.
type Builder interface {
	SaveRecipe(ctx context.Context, data []byte) (string, error)
	Recipe(ctx context.Context, id string) (*recipe.Recipe, error)
	Image(ctx context.Context, req service.Request) (*service.Artefact, error)
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Installer(ctx context.Context, recipeID, version string) (string, error)
}

// Installers reads installer images from the backing registry.
type Installers interface {
	Manifest(ctx context.Context, tagOrDigest string) (*oci.Manifest, error)
	Blob(ctx context.Context, digest string) (io.ReadCloser, int64, error)
}

// Server is the public HTTP API.
type Server struct {
	builder    Builder
	installers Installers
	logger     *zap.Logger
	// requestWait bounds how long a request waits for a build.
	requestWait time.Duration
	// publicURL is the base URL in iPXE scripts; empty means the URL the
	// client used.
	publicURL string
	// schematics is the Image Factory compatibility layer, or nil when it
	// is off.
	schematics Schematics
}

// NewServer returns the API server.
func NewServer(builder Builder, installers Installers, logger *zap.Logger, requestWait time.Duration, publicURL string) *Server {
	return &Server{
		builder:     builder,
		installers:  installers,
		logger:      logger,
		requestWait: requestWait,
		publicURL:   strings.TrimSuffix(publicURL, "/"),
	}
}

// Handler returns the routes of the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /recipes", s.postRecipe)
	mux.HandleFunc("GET /recipes/{id}", s.getRecipe)
	mux.HandleFunc("GET /image/{id}/{version}/{kind}", s.getImage)
	mux.HandleFunc("GET /pxe/{id}/{version}", s.getPXE)
	s.registerRegistry(mux)

	if s.schematics != nil {
		s.registerFactory(mux)
	}

	return mux
}

func (s *Server) postRecipe(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, recipe.MaxSize))
	if err != nil {
		s.fail(w, fmt.Errorf("%w: reading the recipe: %w", service.ErrInvalid, err))

		return
	}

	id, err := s.builder.SaveRecipe(r.Context(), data)
	if err != nil {
		s.fail(w, err)

		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Server) getRecipe(w http.ResponseWriter, r *http.Request) {
	rec, err := s.builder.Recipe(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write(rec.CanonicalJSON()) // an error means the client is gone
}

// getImage serves an image file, or with the suffix .bundle its signature.
func (s *Server) getImage(w http.ResponseWriter, r *http.Request) {
	schematic, err := s.storedSchematic(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)

		return
	}

	if schematic != nil {
		s.getFactoryImage(w, r, schematic)

		return
	}

	kind, wantBundle := strings.CutSuffix(r.PathValue("kind"), ".bundle")

	ctx, cancel := context.WithTimeout(r.Context(), s.requestWait)
	defer cancel()

	art, err := s.builder.Image(ctx, imageRequest(r, kind))
	if err != nil {
		s.fail(w, err)

		return
	}

	key, name := art.Key, art.FileName

	if wantBundle {
		if art.SignatureKey == "" {
			s.fail(w, fmt.Errorf("%w: this service does not sign images", service.ErrNotFound))

			return
		}

		key, name = art.SignatureKey, art.FileName+".bundle"
	}

	s.serveFile(w, r, key, name)
}

func imageRequest(r *http.Request, kind string) service.Request {
	return service.Request{
		RecipeID: r.PathValue("id"),
		Version:  r.PathValue("version"),
		Kind:     kind,
		Arch:     queryOr(r, "arch", "amd64"),
		Platform: queryOr(r, "platform", "metal"),
	}
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, key, name string) {
	rc, size, err := s.builder.Open(r.Context(), key)
	if err != nil {
		s.fail(w, err)

		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))

	if _, err := io.Copy(w, rc); err != nil {
		s.logger.Info("client stopped reading a file", zap.String("key", key), zap.Error(err))
	}
}

func queryOr(r *http.Request, name, fallback string) string {
	if v := r.URL.Query().Get(name); v != "" {
		return v
	}

	return fallback
}

// fail writes the error with the status that its kind calls for.
func (s *Server) fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError

	switch {
	case errors.Is(err, service.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, service.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, service.ErrStillBuilding):
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))

		status = http.StatusAccepted
	default:
		s.logger.Error("request failed", zap.Error(err))
	}

	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Error messages name paths such as kernel-<arch>; keep them readable.
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.Encode(body) // an error means the client is gone
}
