// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package factory_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/service"
)

const recipeID = "caf8614f0f3ed6d650dd347d6a732170b3a16a18df089eaf716643b45f112a3a"

func TestImageFactoryPathsMapToImageBuilderRequests(t *testing.T) {
	cases := map[string]service.Request{
		"kernel-amd64":                    {Kind: "kernel", Arch: "amd64", Platform: "metal"},
		"initramfs-arm64.xz":              {Kind: "initramfs", Arch: "arm64", Platform: "metal"},
		"cmdline-metal-amd64":             {Kind: "cmdline", Arch: "amd64", Platform: "metal"},
		"cmdline-digital-ocean-amd64":     {Kind: "cmdline", Arch: "amd64", Platform: "digital-ocean"},
		"metal-amd64.iso":                 {Kind: "iso", Arch: "amd64", Platform: "metal"},
		"metal-arm64-secureboot.iso":      {Kind: "secureboot-iso", Arch: "arm64", Platform: "metal"},
		"metal-amd64-uki.efi":             {Kind: "metal-uki", Arch: "amd64", Platform: "metal"},
		"metal-amd64-secureboot-uki.efi":  {Kind: "secureboot-metal-uki", Arch: "amd64", Platform: "metal"},
		"installer-amd64.tar":             {Kind: "installer", Arch: "amd64", Platform: "metal"},
		"metal-installer-arm64.tar":       {Kind: "installer", Arch: "arm64", Platform: "metal"},
		"installer-amd64-secureboot.tar":  {Kind: "secureboot-installer", Arch: "amd64", Platform: "metal"},
		"metal-amd64.raw.zst":             {Kind: "metal", Arch: "amd64", Platform: "metal"},
		"metal-amd64-secureboot.raw.zst":  {Kind: "secureboot-metal", Arch: "amd64", Platform: "metal"},
		"aws-arm64.raw.zst":               {Kind: "aws", Arch: "arm64", Platform: "metal"},
		"digital-ocean-amd64.raw.gz":      {Kind: "digital-ocean", Arch: "amd64", Platform: "metal"},
		"gcp-amd64.raw.tar.gz":            {Kind: "gcp", Arch: "amd64", Platform: "metal"},
		"nocloud-amd64-secureboot.raw.xz": {Kind: "secureboot-nocloud", Arch: "amd64", Platform: "metal"},
	}

	for path, want := range cases {
		t.Run(path, func(t *testing.T) {
			asset, err := factory.ParseAsset(path)
			if err != nil {
				t.Fatalf("ParseAsset: %v", err)
			}

			got, err := asset.Request(recipeID, "v1.15.0", &factory.Translation{})
			if err != nil {
				t.Fatalf("Request: %v", err)
			}

			want.RecipeID, want.Version = recipeID, "v1.15.0"
			if got != want {
				t.Errorf("request %+v, want %+v", got, want)
			}

			if err := got.Validate(); err != nil {
				t.Errorf("the service would reject the request: %v", err)
			}
		})
	}
}

func TestA4096ByteSectorSchematicBuildsTheMetal4kProfile(t *testing.T) {
	asset, err := factory.ParseAsset("metal-amd64.raw.zst")
	if err != nil {
		t.Fatal(err)
	}

	got, err := asset.Request(recipeID, "v1.15.0", &factory.Translation{SectorSize: 4096})
	if err != nil {
		t.Fatal(err)
	}

	if got.Kind != "metal-4k" {
		t.Errorf("kind %s, want metal-4k", got.Kind)
	}
}

func TestUnsupportedPathsNameTheAlternative(t *testing.T) {
	cases := []struct {
		path        string
		translation factory.Translation
		message     string
	}{
		{"talosctl-linux-amd64", factory.Translation{}, "it serves kernel-<arch>"},
		{"kernel-riscv64", factory.Translation{}, "is not an Image Factory path"},
		{"aws-amd64.iso", factory.Translation{}, "use metal-amd64.iso"},
		{"aws-installer-amd64.tar", factory.Translation{}, "use metal-installer-amd64.tar"},
		{"cmdline-metal-amd64-secureboot", factory.Translation{}, "use cmdline-metal-amd64"},
		{"metal-amd64-secureboot.iso", factory.Translation{SecureBootOptions: true}, "remove them from the schematic"},
		{"aws-amd64.raw.zst", factory.Translation{SectorSize: 4096}, "use metal-amd64.raw.zst"},
		{"plan9-amd64.raw.zst", factory.Translation{}, "the imager has no profile plan9"},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			asset, err := factory.ParseAsset(tc.path)
			if err == nil {
				_, err = asset.Request(recipeID, "v1.15.0", &tc.translation)
			}

			if !errors.Is(err, service.ErrInvalid) {
				t.Fatalf("error %v, want one that wraps ErrInvalid", err)
			}

			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("error %q does not contain %q", err, tc.message)
			}
		})
	}
}

func TestADiskImageInAnotherFormatNamesTheFileTheImagerBuilds(t *testing.T) {
	asset, err := factory.ParseAsset("metal-amd64.raw.xz")
	if err != nil {
		t.Fatal(err)
	}

	err = asset.CheckFileName("metal-amd64.raw.zst")
	if err == nil || !strings.Contains(err.Error(), "metal-amd64.raw.zst") {
		t.Errorf("CheckFileName = %v, want an error naming metal-amd64.raw.zst", err)
	}

	if err := asset.CheckFileName("metal-amd64.raw.xz"); err != nil {
		t.Errorf("CheckFileName of the same name = %v", err)
	}
}
