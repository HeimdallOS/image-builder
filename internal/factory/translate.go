// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package factory lets clients of Sidero's Image Factory use image-builder:
// it accepts schematics, translates each into an image recipe, keeps the
// mapping between the two IDs, and maps the image paths of the Image
// Factory to image-builder requests. The recipe core does not depend on
// this package.
package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/HeimdallOS/image-builder/internal/factory/schematic"
	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

// officialPrefix starts the name of every official extension and overlay
// image of the Image Factory.
const officialPrefix = "siderolabs/"

// Translation is a schematic turned into a recipe, with the schematic
// options that are not part of a recipe because they select the kind of
// image instead.
type Translation struct {
	Recipe *recipe.Recipe
	// SectorSize is the sector size of disk images: 0 or 512 for the
	// default, or 4096.
	SectorSize uint
	// SecureBootOptions is true when the schematic sets Secure Boot key
	// enrolment options, which image-builder does not support.
	SecureBootOptions bool
}

// Translate turns a schematic into a recipe whose extensions and overlay
// are in the catalog. Fields that a recipe cannot express are an error
// that names the field and what to do instead.
func Translate(s *schematic.Schematic, c *catalog.Catalog) (*Translation, error) {
	if err := checkSupported(s); err != nil {
		return nil, err
	}

	extensions, err := extensionNames(s.Customization.SystemExtensions.OfficialExtensions, c)
	if err != nil {
		return nil, err
	}

	overlay, err := translateOverlay(s.Overlay, c)
	if err != nil {
		return nil, err
	}

	meta := make([]recipe.MetaValue, 0, len(s.Customization.Meta))
	for _, m := range s.Customization.Meta {
		meta = append(meta, recipe.MetaValue{Key: m.Key, Value: m.Value})
	}

	r, err := newRecipe(recipe.Recipe{
		Extensions: extensions,
		KernelArgs: s.Customization.ExtraKernelArgs,
		Meta:       meta,
		Overlay:    overlay,
	})
	if err != nil {
		return nil, err
	}

	sb := s.Customization.SecureBoot

	return &Translation{
		Recipe:            r,
		SectorSize:        s.Customization.DiskImage.SectorSize,
		SecureBootOptions: sb.EnrollKeys != "" || sb.IncludeWellKnownCertificates,
	}, nil
}

// checkSupported rejects the schematic fields that image-builder cannot
// build.
func checkSupported(s *schematic.Schematic) error {
	c := s.Customization

	var errs []error

	if s.Owner != "" {
		errs = append(errs, errors.New("the owner field belongs to the Enterprise edition of the Image Factory; image-builder has no accounts, remove the field"))
	}

	if c.EmbeddedMachineConfiguration != "" {
		errs = append(errs, errors.New("customization.embeddedMachineConfiguration is not supported: apply the configuration with talosctl apply-config, or serve it and pass its URL with the talos.config= kernel argument"))
	}

	if c.Bootloader != schematic.BootloaderNone {
		errs = append(errs, fmt.Errorf("customization.bootloader %s is not supported: remove the field and the imager picks the bootloader for the image", c.Bootloader))
	}

	switch c.DiskImage.SectorSize {
	case 0, 512, 4096:
	default:
		errs = append(errs, fmt.Errorf("customization.diskImage.sectorSize %d is not supported: use 512 or 4096", c.DiskImage.SectorSize))
	}

	return errors.Join(errs...)
}

// extensionNames maps official extension names, such as
// siderolabs/iscsi-tools, to catalog names, such as iscsi-tools.
func extensionNames(official []string, c *catalog.Catalog) ([]string, error) {
	known := c.ExtensionNames()
	names := make([]string, 0, len(official))

	var errs []error

	for _, full := range official {
		name, ok := strings.CutPrefix(full, officialPrefix)

		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("extension %q is not an official extension name such as siderolabs/iscsi-tools", full))
		case !slices.Contains(known, name):
			errs = append(errs, fmt.Errorf("extension %q has no HeimdallOS build in the extension catalog; the catalog has: %s", full, officialNames(known)))
		default:
			names = append(names, name)
		}
	}

	return names, errors.Join(errs...)
}

// translateOverlay checks that the overlay is in the catalog with the same
// image, and turns its options into strings, which is what the imager's
// --overlay-option flag takes.
func translateOverlay(o schematic.Overlay, c *catalog.Catalog) (*recipe.Overlay, error) {
	if o.Name == "" && o.Image == "" && len(o.Options) == 0 {
		return nil, nil
	}

	entry := findOverlay(c, o.Name)
	if entry == nil {
		return nil, fmt.Errorf("overlay %q is not in the catalog; the catalog has: %s", o.Name, strings.Join(c.OverlayNames(), ", "))
	}

	if !sameRepository(entry, o.Image) {
		return nil, fmt.Errorf("overlay %q comes from %s in the catalog, not from %q", o.Name, repository(entry.Images[0].Image), o.Image)
	}

	options := make(map[string]string, len(o.Options))

	for key, value := range o.Options {
		s, err := optionString(value)
		if err != nil {
			return nil, fmt.Errorf("overlay option %q: %w", key, err)
		}

		options[key] = s
	}

	return &recipe.Overlay{Name: o.Name, Options: options}, nil
}

// optionString writes a scalar option value as the string that the imager
// passes on. Lists and maps cannot be passed as a flag value.
func optionString(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case uint64:
		return strconv.FormatUint(v, 10), nil
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	default:
		return "", fmt.Errorf("value of type %T is not supported: image-builder passes overlay options as strings, use a string, a number or a boolean", v)
	}
}

func findOverlay(c *catalog.Catalog, name string) *catalog.OverlayEntry {
	for i := range c.Overlays {
		if c.Overlays[i].Name == name {
			return &c.Overlays[i]
		}
	}

	return nil
}

// sameRepository reports whether every image of the catalog entry comes
// from the repository the schematic names, written with or without the
// ghcr.io host as the Image Factory accepts it.
func sameRepository(entry *catalog.OverlayEntry, image string) bool {
	for _, img := range entry.Images {
		repo := repository(img.Image)
		if repo != image && repo != "ghcr.io/"+image {
			return false
		}
	}

	return true
}

// repository strips the tag and digest from an image reference.
func repository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")

	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}

	return ref
}

func officialNames(names []string) string {
	full := make([]string, len(names))
	for i, n := range names {
		full[i] = officialPrefix + n
	}

	return strings.Join(full, ", ")
}

// newRecipe validates and normalises a recipe by passing it through the
// recipe parser, so that a translated recipe obeys the same rules and has
// the same ID as one a user writes by hand.
func newRecipe(r recipe.Recipe) (*recipe.Recipe, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("encoding the translated recipe: %w", err)
	}

	parsed, err := recipe.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("the schematic does not make a valid recipe: %w", err)
	}

	return parsed, nil
}
