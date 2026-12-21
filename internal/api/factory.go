// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/service"
)

// Schematics is the Image Factory compatibility layer.
type Schematics interface {
	Save(ctx context.Context, data []byte) (*factory.Entry, error)
	Lookup(ctx context.Context, id string) (*factory.Entry, error)
	Schematics(ctx context.Context, recipeID string) ([]string, error)
}

// pxePath is the last segment of an Image Factory network boot path, such
// as metal-amd64.
var pxePath = regexp.MustCompile(`^([a-z0-9-]+)-(amd64|arm64)(-secureboot)?$`)

// WithSchematics enables the Image Factory API: schematics, image paths,
// network boot paths and installer repositories under the same names as
// the Image Factory uses.
func (s *Server) WithSchematics(l Schematics) *Server {
	s.schematics = l

	return s
}

func (s *Server) registerFactory(mux *http.ServeMux) {
	mux.HandleFunc("POST /schematics", s.postSchematic)
	mux.HandleFunc("GET /schematics/{id}", s.getSchematic)
	mux.HandleFunc("GET /schematics/{id}/recipe", s.getSchematicRecipe)
	mux.HandleFunc("GET /recipes/{id}/schematics", s.getRecipeSchematics)
	mux.HandleFunc("GET /pxe/{id}/{version}/{path}", s.getFactoryPXE)
}

func (s *Server) postSchematic(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, factory.MaxSize))
	if err != nil {
		s.fail(w, fmt.Errorf("%w: reading the schematic: %w", service.ErrInvalid, err))

		return
	}

	e, err := s.schematics.Save(r.Context(), data)
	if err != nil {
		s.fail(w, err)

		return
	}

	// id and schematic are the fields of the Image Factory; clients that
	// do not know recipeID ignore it.
	writeJSON(w, http.StatusCreated, map[string]string{"id": e.ID, "schematic": e.Schematic, "recipeID": e.RecipeID})
}

func (s *Server) getSchematic(w http.ResponseWriter, r *http.Request) {
	e, err := s.schematics.Lookup(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)

		return
	}

	w.Header().Set("Content-Type", "application/yaml")
	io.WriteString(w, e.Schematic) // an error means the client is gone
}

func (s *Server) getSchematicRecipe(w http.ResponseWriter, r *http.Request) {
	e, err := s.schematics.Lookup(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)

		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"schematicID": e.ID,
		"recipeID":    e.RecipeID,
		"recipe":      json.RawMessage(e.Translation.Recipe.CanonicalJSON()),
	})
}

func (s *Server) getRecipeSchematics(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if _, err := s.builder.Recipe(r.Context(), id); err != nil {
		s.fail(w, err)

		return
	}

	ids, err := s.schematics.Schematics(r.Context(), id)
	if err != nil {
		s.fail(w, err)

		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"recipeID": id, "schematics": ids})
}

// storedSchematic returns the schematic with the ID, or nil when the ID is
// not a stored schematic, so that the caller treats it as a recipe ID.
func (s *Server) storedSchematic(ctx context.Context, id string) (*factory.Entry, error) {
	if s.schematics == nil {
		return nil, nil
	}

	e, err := s.schematics.Lookup(ctx, id)
	if errors.Is(err, service.ErrNotFound) || errors.Is(err, service.ErrInvalid) {
		return nil, nil
	}

	return e, err
}

// getFactoryImage serves an Image Factory path such as metal-amd64.iso for
// a schematic.
func (s *Server) getFactoryImage(w http.ResponseWriter, r *http.Request, e *factory.Entry) {
	asset, err := factory.ParseAsset(r.PathValue("kind"))
	if err != nil {
		s.fail(w, err)

		return
	}

	req, err := asset.Request(e.RecipeID, factoryVersion(r.PathValue("version")), e.Translation)
	if err != nil {
		s.fail(w, err)

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.requestWait)
	defer cancel()

	art, err := s.builder.Image(ctx, req)
	if err != nil {
		s.fail(w, err)

		return
	}

	if err := asset.CheckFileName(art.FileName); err != nil {
		s.fail(w, err)

		return
	}

	s.serveFile(w, r, art.Key, queryOr(r, "filename", asset.File))
}

// getFactoryPXE serves the iPXE script of an Image Factory network boot
// path, /pxe/<schematic>/<version>/<platform>-<arch>.
func (s *Server) getFactoryPXE(w http.ResponseWriter, r *http.Request) {
	e, err := s.schematics.Lookup(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)

		return
	}

	path := r.PathValue("path")

	m := pxePath.FindStringSubmatch(path)
	if m == nil {
		s.fail(w, fmt.Errorf("%w: network boot path %q is not <platform>-<arch>, such as metal-amd64", service.ErrInvalid, path))

		return
	}

	if m[3] != "" {
		s.fail(w, fmt.Errorf("%w: %s: network boot of Secure Boot images is not supported; use %s-%s", service.ErrInvalid, path, m[1], m[2]))

		return
	}

	version := factoryVersion(r.PathValue("version"))

	ctx, cancel := context.WithTimeout(r.Context(), s.requestWait)
	defer cancel()

	cmdline, err := s.buildBootParts(ctx, service.Request{RecipeID: e.RecipeID, Version: version, Arch: m[2], Platform: m[1]})
	if err != nil {
		s.fail(w, err)

		return
	}

	base := fmt.Sprintf("%s/image/%s/%s", s.baseURL(r), e.ID, version)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "#!ipxe\nkernel %s/kernel-%s initrd=initramfs.xz %s\ninitrd --name initramfs.xz %s/initramfs-%s.xz\nboot\n",
		base, m[2], cmdline, base, m[2])
}

// factoryVersion adds the v that the Image Factory lets clients leave out.
func factoryVersion(v string) string {
	if v != "" && !strings.HasPrefix(v, "v") {
		return "v" + v
	}

	return v
}

// installerRepository checks the repository part of an Image Factory
// installer reference: installer/<id> and metal-installer/<id> serve the
// installer, other platforms and Secure Boot installers are not built.
func installerRepository(repo string) error {
	switch {
	case repo == "installer" || repo == "metal-installer":
		return nil
	case strings.HasSuffix(repo, "-secureboot"):
		return fmt.Errorf("%w: Secure Boot installers (%s) are not served; use installer/<id>", service.ErrNotFound, repo)
	case strings.HasSuffix(repo, "-installer"):
		return fmt.Errorf("%w: installers for the %s platform are not built; use metal-installer/<id> or installer/<id>",
			service.ErrNotFound, strings.TrimSuffix(repo, "-installer"))
	default:
		return fmt.Errorf("%w: repository %s does not exist here; use installer/<id> or metal-installer/<id>", service.ErrNotFound, repo)
	}
}
