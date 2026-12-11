// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// testCatalog has an extension that moved to a new image at v1.16.0 and an
// overlay that exists only for arm64.
const testCatalog = `
extensions:
  - name: iscsi-tools
    images:
      - since: v1.15.0-0
        until: v1.16.0-0
        image: example.com/iscsi-tools:v1@` + digestA + `
      - since: v1.16.0-0
        image: example.com/iscsi-tools:v2@` + digestB + `
  - name: util-linux-tools
    images:
      - since: v1.15.0-0
        image: example.com/util-linux-tools:v1@` + digestA + `
overlays:
  - name: rpi_generic
    arch: arm64
    images:
      - since: v1.15.0-0
        image: example.com/sbc-raspberrypi:v1@` + digestA + `
`

func TestEmbeddedCatalogIsValid(t *testing.T) {
	c, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}

	if len(c.ExtensionNames()) == 0 || len(c.OverlayNames()) == 0 {
		t.Error("the embedded catalog lists no extensions or no overlays")
	}
}

func TestLoadRejectsInvalidCatalogs(t *testing.T) {
	tests := []struct {
		name    string
		catalog string
		wantErr string
	}{
		{
			name:    "rejects an image pinned only by tag",
			catalog: "extensions: [{name: a, images: [{since: v1.15.0, image: example.com/a:v1}]}]",
			wantErr: "is not pinned by a sha256 digest",
		},
		{
			name:    "rejects a version without the v prefix",
			catalog: "extensions: [{name: a, images: [{since: 1.15.0, image: example.com/a@" + digestA + "}]}]",
			wantErr: "is not a semantic version",
		},
		{
			name: "rejects overlapping version ranges",
			catalog: "extensions: [{name: a, images: [" +
				"{since: v1.15.0, image: example.com/a@" + digestA + "}, " +
				"{since: v1.16.0, image: example.com/a@" + digestB + "}]}]",
			wantErr: "overlaps",
		},
		{
			name: "rejects a name listed twice",
			catalog: "extensions: [{name: a, images: [{since: v1.15.0, image: example.com/a@" + digestA + "}]}]\n" +
				"overlays: [{name: a, images: [{since: v1.15.0, image: example.com/a@" + digestA + "}]}]",
			wantErr: `lists "a" more than once`,
		},
		{
			name:    "rejects an entry without images",
			catalog: "extensions: [{name: a}]",
			wantErr: "has no images",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := catalog.Load([]byte(tt.catalog))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestResolvePicksTheImageForTheVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "uses the first image for a development build", version: "v1.15.0-dev.8", want: "example.com/iscsi-tools:v1@" + digestA},
		{name: "uses the first image for a release of the first range", version: "v1.15.3", want: "example.com/iscsi-tools:v1@" + digestA},
		{name: "uses the second image from the start of its range", version: "v1.16.0-alpha.0", want: "example.com/iscsi-tools:v2@" + digestB},
	}

	c := mustLoad(t)
	r := mustParse(t, "extensions: [iscsi-tools]")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := c.Resolve(r, tt.version, "amd64")
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(plan.ExtensionImages, []string{tt.want}) {
				t.Errorf("ExtensionImages = %v, want [%s]", plan.ExtensionImages, tt.want)
			}
		})
	}
}

func TestResolveReportsWhatIsMissing(t *testing.T) {
	tests := []struct {
		name    string
		recipe  string
		version string
		arch    string
		wantErr string
	}{
		{
			name:    "names the known extensions when one is unknown",
			recipe:  "extensions: [drbd]",
			version: "v1.15.0",
			wantErr: `no extension named "drbd"; known extensions: iscsi-tools, util-linux-tools`,
		},
		{
			name:    "reports an extension without an image for an older version",
			recipe:  "extensions: [iscsi-tools]",
			version: "v1.14.8",
			wantErr: `extension "iscsi-tools" has no image for HeimdallOS v1.14.8`,
		},
		{
			name:    "reports an overlay for another architecture",
			recipe:  "overlay: {name: rpi_generic}",
			version: "v1.15.0",
			arch:    "amd64",
			wantErr: `overlay "rpi_generic" exists only for arm64, not for amd64`,
		},
		{
			name:    "rejects a version that is not semantic",
			recipe:  "extensions: [iscsi-tools]",
			version: "latest",
			wantErr: `version "latest" is not a semantic version`,
		},
	}

	c := mustLoad(t)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.Resolve(mustParse(t, tt.recipe), tt.version, tt.arch)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Resolve() error = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestImagerArgsListEveryCustomisation(t *testing.T) {
	r := mustParse(t, `
extensions: [util-linux-tools, iscsi-tools]
kernelArgs: [-quiet, console=ttyS0]
meta: [{key: 10, value: "a=b"}]
overlay: {name: rpi_generic, options: {z: "1", a: "2"}}
`)

	plan, err := mustLoad(t).Resolve(r, "v1.15.0", "arm64")
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"--system-extension-image=example.com/iscsi-tools:v1@" + digestA,
		"--system-extension-image=example.com/util-linux-tools:v1@" + digestA,
		"--extra-kernel-arg=-quiet",
		"--extra-kernel-arg=console=ttyS0",
		"--meta=0xa=a=b",
		"--overlay-name=rpi_generic",
		"--overlay-image=example.com/sbc-raspberrypi:v1@" + digestA,
		"--overlay-option=a=2",
		"--overlay-option=z=1",
	}

	if got := plan.ImagerArgs(); !slices.Equal(got, want) {
		t.Errorf("ImagerArgs() =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func mustLoad(t *testing.T) *catalog.Catalog {
	t.Helper()

	c, err := catalog.Load([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func mustParse(t *testing.T, doc string) *recipe.Recipe {
	t.Helper()

	r, err := recipe.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	return r
}
