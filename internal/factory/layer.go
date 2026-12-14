// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sync"

	"github.com/HeimdallOS/image-builder/internal/factory/schematic"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

// MaxSize is the largest schematic document that Save accepts, in bytes.
const MaxSize = 64 << 10

var idPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Store keeps the mapping between schematics and recipes, in the same
// object store as the recipes.
type Store interface {
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Put(ctx context.Context, key string, r io.Reader, size int64) error
}

// Recipes stores the recipe that a schematic translates to.
type Recipes interface {
	SaveRecipe(ctx context.Context, data []byte) (string, error)
}

// Entry is a stored schematic with its recipe.
type Entry struct {
	ID       string `json:"id"`
	RecipeID string `json:"recipeID"`
	// Schematic is the canonical YAML form, whose hash is ID.
	Schematic   string       `json:"schematic"`
	Translation *Translation `json:"-"`
}

// Layer stores schematics and maps them to recipes.
type Layer struct {
	store   Store
	recipes Recipes
	catalog *catalog.Catalog

	// indexMu serialises updates of the per-recipe lists of schematics.
	// The service runs as one replica, so a process lock is enough.
	indexMu sync.Mutex
}

// NewLayer returns the compatibility layer.
func NewLayer(store Store, recipes Recipes, c *catalog.Catalog) *Layer {
	return &Layer{store: store, recipes: recipes, catalog: c}
}

func schematicKey(id string) string { return "factory/schematics/" + id + ".json" }

func recipeIndexKey(recipeID string) string { return "factory/recipes/" + recipeID + ".json" }

// Prepare parses and translates a schematic without storing anything.
func Prepare(data []byte, c *catalog.Catalog) (*Entry, error) {
	if len(data) > MaxSize {
		return nil, fmt.Errorf("%w: the schematic is %d bytes, the limit is %d", service.ErrInvalid, len(data), MaxSize)
	}

	s, err := schematic.Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", service.ErrInvalid, err)
	}

	return prepare(s, c)
}

func prepare(s *schematic.Schematic, c *catalog.Catalog) (*Entry, error) {
	canonical, err := s.Marshal()
	if err != nil {
		return nil, fmt.Errorf("encoding the schematic: %w", err)
	}

	id, err := s.ID()
	if err != nil {
		return nil, fmt.Errorf("computing the schematic ID: %w", err)
	}

	t, err := Translate(s, c)
	if err != nil {
		return nil, fmt.Errorf("%w: schematic %s: %w", service.ErrInvalid, id, err)
	}

	return &Entry{ID: id, RecipeID: t.Recipe.ID(), Schematic: string(canonical), Translation: t}, nil
}

// Save stores a schematic and its recipe and returns the entry.
func (l *Layer) Save(ctx context.Context, data []byte) (*Entry, error) {
	e, err := Prepare(data, l.catalog)
	if err != nil {
		return nil, err
	}

	recipeID, err := l.recipes.SaveRecipe(ctx, e.Translation.Recipe.CanonicalJSON())
	if err != nil {
		return nil, err
	}

	if recipeID != e.RecipeID {
		return nil, fmt.Errorf("the service stored the recipe of schematic %s as %s, expected %s", e.ID, recipeID, e.RecipeID)
	}

	if err := l.putJSON(ctx, schematicKey(e.ID), e); err != nil {
		return nil, err
	}

	if err := l.index(ctx, e.RecipeID, e.ID); err != nil {
		return nil, err
	}

	return e, nil
}

// Lookup returns a stored schematic. The error wraps service.ErrNotFound
// when the schematic was never posted to this service.
func (l *Layer) Lookup(ctx context.Context, id string) (*Entry, error) {
	if !idPattern.MatchString(id) {
		return nil, fmt.Errorf("%w: schematic ID %q is invalid: it must be 64 lower-case hexadecimal digits", service.ErrInvalid, id)
	}

	var stored Entry

	if err := l.getJSON(ctx, schematicKey(id), &stored); err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, fmt.Errorf("schematic %s is not stored; POST it to /schematics first: %w", id, service.ErrNotFound)
		}

		return nil, err
	}

	s, err := schematic.Unmarshal([]byte(stored.Schematic))
	if err != nil {
		return nil, fmt.Errorf("parsing stored schematic %s: %w", id, err)
	}

	return prepare(s, l.catalog)
}

// Schematics returns the IDs of the stored schematics that translate to a
// recipe, sorted.
func (l *Layer) Schematics(ctx context.Context, recipeID string) ([]string, error) {
	if err := recipe.ValidateID(recipeID); err != nil {
		return nil, fmt.Errorf("%w: %w", service.ErrInvalid, err)
	}

	var ids []string

	err := l.getJSON(ctx, recipeIndexKey(recipeID), &ids)
	if errors.Is(err, service.ErrNotFound) {
		return []string{}, nil
	}

	return ids, err
}

// index adds a schematic to the list of its recipe.
func (l *Layer) index(ctx context.Context, recipeID, id string) error {
	l.indexMu.Lock()
	defer l.indexMu.Unlock()

	ids, err := l.Schematics(ctx, recipeID)
	if err != nil {
		return err
	}

	if slices.Contains(ids, id) {
		return nil
	}

	ids = append(ids, id)
	slices.Sort(ids)

	return l.putJSON(ctx, recipeIndexKey(recipeID), ids)
}

func (l *Layer) putJSON(ctx context.Context, key string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", key, err)
	}

	if err := l.store.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return fmt.Errorf("storing %s: %w", key, err)
	}

	return nil
}

func (l *Layer) getJSON(ctx context.Context, key string, v any) error {
	rc, _, err := l.store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("reading %s: %w", key, err)
	}
	defer rc.Close()

	if err := json.NewDecoder(io.LimitReader(rc, 4*MaxSize)).Decode(v); err != nil {
		return fmt.Errorf("decoding %s: %w", key, err)
	}

	return nil
}
