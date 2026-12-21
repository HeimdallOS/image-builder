// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"

	"go.uber.org/zap"
	"golang.org/x/mod/semver"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// signatureTagPattern matches the tags under which cosign stores the
// signatures and attestations of an image: the digest of the image with
// the colon replaced by a dash.
var signatureTagPattern = regexp.MustCompile(`^sha256-[0-9a-f]{64}(\.(sig|att|sbom))?$`)

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// registerRegistry adds the read-only OCI distribution endpoint. The
// repository installer/<id> holds one tag per HeimdallOS version; the first
// request for a tag builds the installer. <id> is a recipe ID, or a
// schematic ID when the Image Factory layer is on, which also serves the
// same installer as metal-installer/<schematic-id>.
func (s *Server) registerRegistry(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		writeJSON(w, http.StatusOK, map[string]string{})
	})
	mux.HandleFunc("GET /v2/{repo}/{id}/manifests/{ref}", s.getManifest)
	mux.HandleFunc("HEAD /v2/{repo}/{id}/manifests/{ref}", s.getManifest)
	mux.HandleFunc("GET /v2/{repo}/{id}/blobs/{digest}", s.getBlob)
	mux.HandleFunc("HEAD /v2/{repo}/{id}/blobs/{digest}", s.getBlob)
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			registryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "this registry is read-only")

			return
		}

		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "only installer/<recipe-id> repositories exist here")
	})
}

// checkRepository answers NAME_UNKNOWN for a repository that is not
// served and reports whether the request may go on.
func (s *Server) checkRepository(w http.ResponseWriter, r *http.Request) bool {
	repo := r.PathValue("repo")

	if repo == "installer" {
		return true
	}

	if s.schematics == nil {
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "only installer/<recipe-id> repositories exist here")

		return false
	}

	if err := installerRepository(repo); err != nil {
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", err.Error())

		return false
	}

	return true
}

func (s *Server) getManifest(w http.ResponseWriter, r *http.Request) {
	if !s.checkRepository(w, r) {
		return
	}

	ref, err := s.manifestRef(r)
	if err != nil {
		s.registryFail(w, err, "MANIFEST_UNKNOWN")

		return
	}

	m, err := s.installers.Manifest(r.Context(), ref)
	if err != nil {
		s.registryFail(w, err, "MANIFEST_UNKNOWN")

		return
	}

	w.Header().Set("Content-Type", m.MediaType)
	w.Header().Set("Docker-Content-Digest", m.Digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(m.Body)))
	w.WriteHeader(http.StatusOK)

	if r.Method == http.MethodGet {
		w.Write(m.Body) // an error means the client is gone
	}
}

// manifestRef maps the reference of a request to a tag or a digest of the
// backing repository. A version builds the installer if needed.
func (s *Server) manifestRef(r *http.Request) (string, error) {
	ref := r.PathValue("ref")

	switch {
	case digestPattern.MatchString(ref), signatureTagPattern.MatchString(ref):
		return ref, nil
	case semver.IsValid(ref):
		ctx, cancel := context.WithTimeout(r.Context(), s.requestWait)
		defer cancel()

		recipeID, err := s.installerRecipe(ctx, r.PathValue("id"))
		if err != nil {
			return "", err
		}

		return s.builder.Installer(ctx, recipeID, ref)
	case ref == "latest":
		return "", fmt.Errorf("%w: the tag latest is not served; name a HeimdallOS version such as v1.15.0", service.ErrNotFound)
	default:
		return "", fmt.Errorf("%w: tag %q is not a HeimdallOS version such as v1.15.0", service.ErrNotFound, ref)
	}
}

// installerRecipe returns the recipe ID of an installer repository: the
// recipe of a stored schematic, or the ID itself.
func (s *Server) installerRecipe(ctx context.Context, id string) (string, error) {
	e, err := s.storedSchematic(ctx, id)
	if err != nil {
		return "", err
	}

	if e != nil {
		return e.RecipeID, nil
	}

	return id, nil
}

func (s *Server) getBlob(w http.ResponseWriter, r *http.Request) {
	if !s.checkRepository(w, r) {
		return
	}

	digest := r.PathValue("digest")
	if !digestPattern.MatchString(digest) {
		registryError(w, http.StatusBadRequest, "DIGEST_INVALID", "the digest must be sha256:<64 hex digits>")

		return
	}

	rc, size, err := s.installers.Blob(r.Context(), digest)
	if err != nil {
		s.registryFail(w, err, "BLOB_UNKNOWN")

		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)

	if r.Method == http.MethodGet {
		if _, err := io.Copy(w, rc); err != nil {
			s.logger.Info("client stopped reading a blob", zap.String("digest", digest), zap.Error(err))
		}
	}
}

// registryFail writes an error in the format of the OCI distribution
// specification.
func (s *Server) registryFail(w http.ResponseWriter, err error, notFoundCode string) {
	switch {
	case errors.Is(err, service.ErrNotFound):
		registryError(w, http.StatusNotFound, notFoundCode, err.Error())
	case errors.Is(err, service.ErrInvalid):
		registryError(w, http.StatusBadRequest, "NAME_INVALID", err.Error())
	case errors.Is(err, service.ErrStillBuilding):
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
		registryError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "the installer is still being built; retry later")
	default:
		s.fail(w, err)
	}
}

func registryError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string][]map[string]string{"errors": {{"code": code, "message": message}}})
}
