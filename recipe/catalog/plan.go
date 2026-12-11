// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package catalog

import (
	"fmt"
	"maps"
	"slices"

	"golang.org/x/mod/semver"

	"github.com/HeimdallOS/image-builder/recipe"
)

// Plan is a recipe resolved for one HeimdallOS version and architecture:
// everything the imager needs to build the image.
type Plan struct {
	// ExtensionImages are pinned image references, in the canonical order
	// of the extension names.
	ExtensionImages []string
	KernelArgs      []string
	Meta            []recipe.MetaValue
	Overlay         *PlannedOverlay
}

// PlannedOverlay is an overlay resolved to its image.
type PlannedOverlay struct {
	Name    string
	Image   string
	Options map[string]string
}

// Check reports an error if the recipe names an extension or an overlay
// that the catalog does not know for any version.
func (c *Catalog) Check(r *recipe.Recipe) error {
	for _, name := range r.Extensions {
		if c.extension(name) == nil {
			return unknownNameError("extension", name, c.ExtensionNames())
		}
	}

	if r.Overlay != nil && c.overlay(r.Overlay.Name) == nil {
		return unknownNameError("overlay", r.Overlay.Name, c.OverlayNames())
	}

	return nil
}

// Resolve turns a recipe into a build plan for a HeimdallOS version, such
// as v1.15.0, and an architecture, such as amd64.
func (c *Catalog) Resolve(r *recipe.Recipe, version, arch string) (*Plan, error) {
	if !semver.IsValid(version) {
		return nil, fmt.Errorf("version %q is not a semantic version with a v prefix, such as v1.15.0", version)
	}

	if err := c.Check(r); err != nil {
		return nil, err
	}

	plan := &Plan{
		KernelArgs: slices.Clone(r.KernelArgs),
		Meta:       slices.Clone(r.Meta),
	}

	for _, name := range r.Extensions {
		image := c.extension(name).imageFor(version)
		if image == "" {
			return nil, fmt.Errorf("extension %q has no image for HeimdallOS %s", name, version)
		}

		plan.ExtensionImages = append(plan.ExtensionImages, image)
	}

	if r.Overlay != nil {
		overlay, err := c.resolveOverlay(r.Overlay, version, arch)
		if err != nil {
			return nil, err
		}

		plan.Overlay = overlay
	}

	return plan, nil
}

func (c *Catalog) resolveOverlay(o *recipe.Overlay, version, arch string) (*PlannedOverlay, error) {
	entry := c.overlay(o.Name)

	if entry.Arch != "" && entry.Arch != arch {
		return nil, fmt.Errorf("overlay %q exists only for %s, not for %s", o.Name, entry.Arch, arch)
	}

	image := entry.imageFor(version)
	if image == "" {
		return nil, fmt.Errorf("overlay %q has no image for HeimdallOS %s", o.Name, version)
	}

	return &PlannedOverlay{Name: o.Name, Image: image, Options: maps.Clone(o.Options)}, nil
}

// ImagerArgs returns the plan as flags of the imager. Every flag is written
// as --name=value, so that a value which starts with a dash is not read as
// a flag. Imagers of every HeimdallOS version accept these flags, including
// those that predate recipe support.
func (p *Plan) ImagerArgs() []string {
	var args []string

	for _, image := range p.ExtensionImages {
		args = append(args, "--system-extension-image="+image)
	}

	for _, arg := range p.KernelArgs {
		args = append(args, "--extra-kernel-arg="+arg)
	}

	for _, v := range p.Meta {
		args = append(args, fmt.Sprintf("--meta=0x%x=%s", v.Key, v.Value))
	}

	if p.Overlay != nil {
		args = append(args, "--overlay-name="+p.Overlay.Name, "--overlay-image="+p.Overlay.Image)

		for _, name := range slices.Sorted(maps.Keys(p.Overlay.Options)) {
			args = append(args, "--overlay-option="+name+"="+p.Overlay.Options[name])
		}
	}

	return args
}
