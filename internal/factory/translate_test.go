// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package factory_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const testCatalog = `
extensions:
  - name: iscsi-tools
    images:
      - since: v1.15.0-0
        image: ghcr.io/siderolabs/iscsi-tools:v1@` + digest + `
  - name: util-linux-tools
    images:
      - since: v1.15.0-0
        image: ghcr.io/siderolabs/util-linux-tools:v1@` + digest + `
overlays:
  - name: rpi_generic
    arch: arm64
    images:
      - since: v1.15.0-0
        image: ghcr.io/siderolabs/sbc-raspberrypi:v0.3.0@` + digest + `
`

func testCat(t *testing.T) *catalog.Catalog {
	t.Helper()

	c, err := catalog.Load([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func mustRecipe(t *testing.T, doc string) *recipe.Recipe {
	t.Helper()

	r, err := recipe.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func TestASchematicTranslatesToTheRecipeAUserWouldWrite(t *testing.T) {
	cases := map[string]struct {
		schematic string
		recipe    string
	}{
		"default schematic": {
			schematic: "customization: {}",
			recipe:    "",
		},
		"extensions in any order": {
			schematic: "customization: {systemExtensions: {officialExtensions: [siderolabs/util-linux-tools, siderolabs/iscsi-tools]}}",
			recipe:    "extensions: [iscsi-tools, util-linux-tools]",
		},
		"kernel arguments keep their order": {
			schematic: "customization: {extraKernelArgs: [console=ttyS0, console=tty0]}",
			recipe:    "kernelArgs: [console=ttyS0, console=tty0]",
		},
		"META values": {
			schematic: "customization: {meta: [{key: 0xa, value: '{}'}]}",
			recipe:    "meta: [{key: 10, value: '{}'}]",
		},
		"overlay with scalar options": {
			schematic: "overlay: {image: siderolabs/sbc-raspberrypi, name: rpi_generic, options: {configTxtAppend: x, count: 2, on: true}}\ncustomization: {}",
			recipe:    "overlay: {name: rpi_generic, options: {configTxtAppend: x, count: '2', on: 'true'}}",
		},
		"overlay image with its registry": {
			schematic: "overlay: {image: ghcr.io/siderolabs/sbc-raspberrypi, name: rpi_generic}\ncustomization: {}",
			recipe:    "overlay: {name: rpi_generic}",
		},
		"Secure Boot options and sector size are kept outside the recipe": {
			schematic: "customization: {secureboot: {enrollKeys: force}, diskImage: {sectorSize: 4096}}",
			recipe:    "",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e, err := factory.Prepare([]byte(tc.schematic), testCat(t))
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}

			want := mustRecipe(t, tc.recipe)
			if e.RecipeID != want.ID() {
				t.Errorf("recipe %s, want %s", e.Translation.Recipe.CanonicalJSON(), want.CanonicalJSON())
			}
		})
	}
}

func TestSchematicFieldsWithoutARecipeEquivalentAreRejected(t *testing.T) {
	cases := map[string]struct {
		schematic string
		message   string
	}{
		"empty body":                   {"", "decoding schematic"},
		"owner":                        {"owner: someone\ncustomization: {}", "Enterprise edition"},
		"embedded configuration":       {"customization: {embeddedMachineConfiguration: 'kind: HostnameConfig'}", "talos.config="},
		"bootloader":                   {"customization: {bootloader: sd-boot}", "customization.bootloader sd-boot"},
		"sector size":                  {"customization: {diskImage: {sectorSize: 1024}}", "use 512 or 4096"},
		"extension not in catalog":     {"customization: {systemExtensions: {officialExtensions: [siderolabs/drbd]}}", `"siderolabs/drbd" has no HeimdallOS build`},
		"extension without prefix":     {"customization: {systemExtensions: {officialExtensions: [iscsi-tools]}}", "not an official extension name"},
		"overlay not in catalog":       {"overlay: {image: siderolabs/sbc-rockchip, name: rock5b}\ncustomization: {}", `overlay "rock5b" is not in the catalog`},
		"overlay from elsewhere":       {"overlay: {image: example.com/rpi, name: rpi_generic}\ncustomization: {}", "comes from ghcr.io/siderolabs/sbc-raspberrypi"},
		"nested overlay option":        {"overlay: {image: siderolabs/sbc-raspberrypi, name: rpi_generic, options: {a: {b: c}}}\ncustomization: {}", `overlay option "a"`},
		"META key 0":                   {"customization: {meta: [{key: 0, value: x}]}", "META key 0 is reserved"},
		"kernel argument with a space": {"customization: {extraKernelArgs: ['a b']}", "contains whitespace"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := factory.Prepare([]byte(tc.schematic), testCat(t))
			if err == nil {
				t.Fatal("Prepare succeeded, want an error")
			}

			if !errors.Is(err, service.ErrInvalid) {
				t.Errorf("error %q does not wrap ErrInvalid, so the API would not answer 400", err)
			}

			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("error %q does not contain %q", err, tc.message)
			}
		})
	}
}
