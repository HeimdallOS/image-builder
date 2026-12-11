// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package catalog maps the extension and overlay names of image recipes to
// container images for each HeimdallOS version.
//
// The catalog is a YAML file. Each name has a list of images, and each
// image covers a range of versions, from since (inclusive) to until
// (exclusive). Images are pinned by digest and the entries for a released
// version never change, so the same recipe and version always resolve to
// the same images.
package catalog

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"
	"golang.org/x/mod/semver"
)

//go:embed catalog.yaml
var embedded []byte

// Catalog lists the system extensions and board overlays that recipes can
// name.
type Catalog struct {
	Extensions []Entry        `yaml:"extensions"`
	Overlays   []OverlayEntry `yaml:"overlays"`
}

// Entry is one extension: its name in recipes and its images by version.
type Entry struct {
	Name        string           `yaml:"name"`
	Description string           `yaml:"description"`
	Images      []VersionedImage `yaml:"images"`
}

// OverlayEntry is one board overlay. Arch is the only architecture that the
// overlay supports, or empty when it supports every architecture.
type OverlayEntry struct {
	Entry `yaml:",inline"`

	Arch string `yaml:"arch,omitempty"`
}

// VersionedImage is the image of an extension or overlay for the HeimdallOS
// versions from Since up to, but not including, Until. An empty Until means
// every later version.
type VersionedImage struct {
	Since string `yaml:"since"`
	Until string `yaml:"until,omitempty"`
	Image string `yaml:"image"`
}

var pinnedImagePattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

// Default returns the catalog embedded in this module.
var Default = sync.OnceValues(func() (*Catalog, error) {
	c, err := Load(embedded)
	if err != nil {
		return nil, fmt.Errorf("loading the embedded catalog: %w", err)
	}

	return c, nil
})

// Load parses and validates a catalog.
func Load(data []byte) (*Catalog, error) {
	var c Catalog

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	if err := decoder.Decode(&c); err != nil {
		return nil, fmt.Errorf("decoding catalog: %w", err)
	}

	if err := c.validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

func (c *Catalog) validate() error {
	entries := make([]Entry, 0, len(c.Extensions)+len(c.Overlays))
	entries = append(entries, c.Extensions...)

	for _, o := range c.Overlays {
		entries = append(entries, o.Entry)
	}

	seen := map[string]bool{}

	for _, e := range entries {
		if e.Name == "" {
			return errors.New("catalog has an entry without a name")
		}

		if seen[e.Name] {
			return fmt.Errorf("catalog lists %q more than once", e.Name)
		}

		seen[e.Name] = true

		if err := validateImages(e); err != nil {
			return fmt.Errorf("catalog entry %q: %w", e.Name, err)
		}
	}

	return nil
}

// validateImages checks that every image is pinned by digest, that every
// version is a semantic version and that the ranges do not overlap.
func validateImages(e Entry) error {
	if len(e.Images) == 0 {
		return errors.New("has no images")
	}

	images := slices.Clone(e.Images)
	slices.SortFunc(images, func(a, b VersionedImage) int { return semver.Compare(a.Since, b.Since) })

	for i, img := range images {
		if !pinnedImagePattern.MatchString(img.Image) {
			return fmt.Errorf("image %q is not pinned by a sha256 digest", img.Image)
		}

		if !semver.IsValid(img.Since) {
			return fmt.Errorf("since %q is not a semantic version with a v prefix", img.Since)
		}

		if img.Until != "" && (!semver.IsValid(img.Until) || semver.Compare(img.Until, img.Since) <= 0) {
			return fmt.Errorf("until %q is not a semantic version after since %q", img.Until, img.Since)
		}

		if i+1 < len(images) && (img.Until == "" || semver.Compare(img.Until, images[i+1].Since) > 0) {
			return fmt.Errorf("the range starting at %s overlaps the range starting at %s", img.Since, images[i+1].Since)
		}
	}

	return nil
}

// imageFor returns the image of the entry for the version, or an empty
// string when no range covers it.
func (e *Entry) imageFor(version string) string {
	for _, img := range e.Images {
		if semver.Compare(version, img.Since) >= 0 && (img.Until == "" || semver.Compare(version, img.Until) < 0) {
			return img.Image
		}
	}

	return ""
}

func (c *Catalog) extension(name string) *Entry {
	for i := range c.Extensions {
		if c.Extensions[i].Name == name {
			return &c.Extensions[i]
		}
	}

	return nil
}

func (c *Catalog) overlay(name string) *OverlayEntry {
	for i := range c.Overlays {
		if c.Overlays[i].Name == name {
			return &c.Overlays[i]
		}
	}

	return nil
}

// ExtensionNames returns the names of all extensions, sorted.
func (c *Catalog) ExtensionNames() []string {
	names := make([]string, 0, len(c.Extensions))

	for _, e := range c.Extensions {
		names = append(names, e.Name)
	}

	slices.Sort(names)

	return names
}

// OverlayNames returns the names of all overlays, sorted.
func (c *Catalog) OverlayNames() []string {
	names := make([]string, 0, len(c.Overlays))

	for _, o := range c.Overlays {
		names = append(names, o.Name)
	}

	slices.Sort(names)

	return names
}

func unknownNameError(kind, name string, known []string) error {
	return fmt.Errorf("the catalog has no %s named %q; known %ss: %s", kind, name, kind, strings.Join(known, ", "))
}
