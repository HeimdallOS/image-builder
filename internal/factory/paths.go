// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package factory

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// AssetKind is the kind of file that an Image Factory path names.
type AssetKind int

// The kinds of Image Factory assets.
const (
	AssetKernel AssetKind = iota
	AssetInitramfs
	AssetCmdline
	AssetISO
	AssetUKI
	AssetInstaller
	AssetDiskImage
)

// Asset is a parsed Image Factory image path such as metal-amd64.iso.
type Asset struct {
	Kind       AssetKind
	Platform   string
	Arch       string
	SecureBoot bool
	// File is the path as the client wrote it, which is also the name the
	// file is served under.
	File string
}

// SupportedPaths lists the Image Factory paths that image-builder serves,
// for error messages and the documentation.
const SupportedPaths = "kernel-<arch>, initramfs-<arch>.xz, cmdline-<platform>-<arch>, metal-<arch>[-secureboot].iso, " +
	"metal-<arch>[-secureboot]-uki.efi, installer-<arch>[-secureboot].tar, metal-installer-<arch>[-secureboot].tar " +
	"and <platform>-<arch>[-secureboot].<disk format>"

const archPattern = `(amd64|arm64)`

var (
	kernelPath    = regexp.MustCompile(`^kernel-` + archPattern + `$`)
	initramfsPath = regexp.MustCompile(`^initramfs-` + archPattern + `\.xz$`)
	cmdlinePath   = regexp.MustCompile(`^cmdline-([a-z0-9-]+)-` + archPattern + `(-secureboot)?$`)
	installerPath = regexp.MustCompile(`^(?:([a-z0-9-]+)-)?installer-` + archPattern + `(-secureboot)?\.tar$`)
	// imagePath matches ISO, UKI and disk image paths. The suffix starts
	// with a dot (.iso, .raw.zst) or is -uki.efi.
	imagePath = regexp.MustCompile(`^([a-z0-9-]+?)-` + archPattern + `(-secureboot)?(-uki\.efi|\.uki\.efi|\.[a-z0-9.]+)$`)
)

// ParseAsset parses the last segment of an Image Factory image path.
func ParseAsset(path string) (Asset, error) {
	a := Asset{File: path, Platform: "metal"}

	if m := kernelPath.FindStringSubmatch(path); m != nil {
		a.Kind, a.Arch = AssetKernel, m[1]

		return a, nil
	}

	if m := initramfsPath.FindStringSubmatch(path); m != nil {
		a.Kind, a.Arch = AssetInitramfs, m[1]

		return a, nil
	}

	if m := cmdlinePath.FindStringSubmatch(path); m != nil {
		a.Kind, a.Platform, a.Arch, a.SecureBoot = AssetCmdline, m[1], m[2], m[3] != ""

		return a, nil
	}

	if m := installerPath.FindStringSubmatch(path); m != nil {
		a.Kind, a.Arch, a.SecureBoot = AssetInstaller, m[2], m[3] != ""
		if m[1] != "" {
			a.Platform = m[1]
		}

		return a, nil
	}

	if m := imagePath.FindStringSubmatch(path); m != nil {
		a.Platform, a.Arch, a.SecureBoot = m[1], m[2], m[3] != ""

		switch m[4] {
		case ".iso":
			a.Kind = AssetISO
		case "-uki.efi", ".uki.efi":
			a.Kind = AssetUKI
		default:
			a.Kind = AssetDiskImage
		}

		return a, nil
	}

	return Asset{}, fmt.Errorf("%w: image path %q is not an Image Factory path that image-builder serves; it serves %s",
		service.ErrInvalid, path, SupportedPaths)
}

// Request maps the asset to an image-builder request for the recipe of a
// schematic. Assets that image-builder does not build are an error that
// names the path to use instead.
func (a Asset) Request(recipeID, version string, t *Translation) (service.Request, error) {
	req := service.Request{RecipeID: recipeID, Version: version, Arch: a.Arch, Platform: "metal"}

	if a.SecureBoot && t.SecureBootOptions {
		return req, a.unsupported("Secure Boot key enrolment options (customization.secureboot) are not supported; remove them from the schematic")
	}

	kind, err := a.kind(t)
	if err != nil {
		return req, err
	}

	req.Kind = kind

	if a.Kind == AssetCmdline {
		req.Platform = a.Platform
	}

	return req, nil
}

// kind returns the image-builder kind: an imager profile or a part.
func (a Asset) kind(t *Translation) (string, error) {
	sb := ""
	if a.SecureBoot {
		sb = "secureboot-"
	}

	switch a.Kind {
	case AssetKernel:
		return "kernel", nil
	case AssetInitramfs:
		return "initramfs", nil
	case AssetCmdline:
		if a.SecureBoot {
			return "", a.unsupported("a Secure Boot image carries its command line inside the UKI; use cmdline-" + a.Platform + "-" + a.Arch)
		}

		return "cmdline", nil
	case AssetISO:
		return sb + "iso", a.metalOnly("ISO images")
	case AssetUKI:
		return sb + "metal-uki", a.metalOnly("UKI images")
	case AssetInstaller:
		return sb + "installer", a.metalOnly("installer images")
	default:
		return a.diskKind(sb, t.SectorSize)
	}
}

func (a Asset) diskKind(sb string, sectorSize uint) (string, error) {
	kind := sb + a.Platform

	if sectorSize == 4096 {
		if a.Platform != "metal" || a.SecureBoot {
			return "", a.unsupported("disk images with 4096-byte sectors are built for the metal platform without Secure Boot only; use metal-" + a.Arch + ".raw.zst")
		}

		kind = "metal-4k"
	}

	if !slices.Contains(service.Profiles, kind) {
		return "", a.unsupported("the imager has no profile " + kind + "; the profiles are " + strings.Join(service.Profiles, ", "))
	}

	return kind, nil
}

func (a Asset) metalOnly(what string) error {
	if a.Platform == "metal" {
		return nil
	}

	return a.unsupported(what + " are built for the metal platform only; use " + strings.Replace(a.File, a.Platform, "metal", 1))
}

func (a Asset) unsupported(reason string) error {
	return fmt.Errorf("%w: %s: %s", service.ErrInvalid, a.File, reason)
}

// CheckFileName reports an error when the imager wrote a different file
// than the client asked for, such as metal-amd64.raw.zst for a request of
// metal-amd64.raw.xz: the profile of a platform fixes the disk format and
// compression.
func (a Asset) CheckFileName(built string) error {
	if a.Kind != AssetDiskImage || built == a.File || built == strings.Replace(a.File, "-secureboot", "", 1) {
		return nil
	}

	return fmt.Errorf("%w: the imager builds %s disk images as %s, not %s; request that path instead", service.ErrInvalid, a.Platform, built, a.File)
}
