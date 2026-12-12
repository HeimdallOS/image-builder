// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

// Profiles are the imager profiles that the service builds. The list
// matches the built-in profiles of the HeimdallOS imager.
var Profiles = []string{
	"iso", "secureboot-iso",
	"metal", "metal-4k", "metal-uki", "secureboot-metal", "secureboot-metal-uki",
	"installer", "secureboot-installer",
	"akamai", "alibabacloud", "aws", "azure", "secureboot-azure",
	"cloudstack", "secureboot-cloudstack", "digital-ocean", "exoscale", "gcp",
	"hcloud", "nocloud", "secureboot-nocloud", "opennebula", "secureboot-opennebula",
	"openstack", "secureboot-openstack", "oracle", "scaleway", "upcloud",
	"vmware", "secureboot-vmware", "vultr",
}

// partKinds are the parts of a boot image that the service builds on their
// own, for network boot. They are built with the platform profile and the
// imager's --output-kind flag.
var partKinds = []string{"kernel", "initramfs", "cmdline"}

var (
	architectures = []string{"amd64", "arm64"}
	platforms     = []string{
		"metal", "akamai", "aws", "azure", "cloudstack", "digital-ocean", "exoscale", "gcp", "hcloud",
		"nocloud", "opennebula", "openstack", "oracle", "scaleway", "upcloud", "vmware", "vultr",
	}
)

// Request identifies one artefact: a recipe, a version, the kind of image
// and its variant.
type Request struct {
	RecipeID string
	Version  string
	Kind     string
	Arch     string
	// Platform is used only by the part kinds: kernel, initramfs, cmdline.
	Platform string
}

// Validate checks every field, so that a request never reaches the imager
// or a storage key with a value that the service does not expect.
func (r Request) Validate() error {
	if err := recipe.ValidateID(r.RecipeID); err != nil {
		return err
	}

	if !semver.IsValid(r.Version) {
		return fmt.Errorf("version %q is not a HeimdallOS version such as v1.15.0", r.Version)
	}

	if !slices.Contains(Profiles, r.Kind) && !slices.Contains(partKinds, r.Kind) {
		return fmt.Errorf("image kind %q is unknown; use one of %s", r.Kind, strings.Join(append(slices.Clone(Profiles), partKinds...), ", "))
	}

	if !slices.Contains(architectures, r.Arch) {
		return fmt.Errorf("architecture %q is unknown; use amd64 or arm64", r.Arch)
	}

	if r.IsPart() && !slices.Contains(platforms, r.Platform) {
		return fmt.Errorf("platform %q is unknown; use one of %s", r.Platform, strings.Join(platforms, ", "))
	}

	return nil
}

// IsPart reports whether the request is for one part of a boot image.
func (r Request) IsPart() bool {
	return slices.Contains(partKinds, r.Kind)
}

// SecureBoot reports whether the image needs Secure Boot signing keys.
func (r Request) SecureBoot() bool {
	return strings.HasPrefix(r.Kind, "secureboot-")
}

// variant names the kind and, for parts, the platform: "iso" or
// "kernel-metal".
func (r Request) variant() string {
	if r.IsPart() {
		return r.Kind + "-" + r.Platform
	}

	return r.Kind
}

// storePrefix is the object store directory of the artefact.
func (r Request) storePrefix() string {
	return path.Join("images", r.RecipeID, r.Version, r.Arch, r.variant())
}

// imagerArgs returns the profile arguments of the imager, before the
// customisation flags of the recipe.
func (r Request) imagerArgs() []string {
	if r.IsPart() {
		// The parts start from the iso profile because its output format is
		// raw: the profiles of disk images compress every output with zstd,
		// and iPXE cannot boot a compressed kernel or read a compressed
		// command line. --platform sets talos.platform for the part.
		return []string{"iso", "--platform=" + r.Platform, "--arch=" + r.Arch, "--output-kind=" + r.Kind}
	}

	return []string{r.Kind, "--arch=" + r.Arch}
}

// supported drops the parts of the plan that the imager rejects for this
// kind. A kernel or an initramfs carries no kernel arguments and no META
// values: the cmdline part and the network boot script carry the kernel
// arguments instead. An installer carries no META values, because the
// imager writes META only into disk images and ISOs.
func (r Request) supported(plan catalog.Plan) catalog.Plan {
	switch {
	case r.IsPart() && r.Kind != "cmdline":
		plan.KernelArgs = nil
		plan.Meta = nil
	case strings.HasSuffix(r.Kind, "installer"):
		plan.Meta = nil
	}

	return plan
}

func (r Request) String() string {
	return path.Join(r.RecipeID, r.Version, r.Arch, r.variant())
}
