// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package recipe_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HeimdallOS/image-builder/recipe"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// TestGolden pins the canonical form and the ID of every recipe in
// testdata. A change to the canonical form changes recipe IDs that users
// already have, so a failure here is a compatibility break, not a test to
// regenerate.
func TestGolden(t *testing.T) {
	var inputs []string

	for _, pattern := range []string{"testdata/*.yaml", "testdata/*.json"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}

		inputs = append(inputs, matches...)
	}

	for _, input := range inputs {
		t.Run(filepath.Base(input), func(t *testing.T) {
			r := parseFile(t, input)
			got := string(r.CanonicalJSON()) + "\n" + r.ID() + "\n"
			golden := input + ".golden"

			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("reading golden file (run go test -update to create it): %v", err)
			}

			if got != string(want) {
				t.Errorf("canonical form and ID changed\ngot:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestRecipesThatBuildTheSameImageShareAnID(t *testing.T) {
	want := parseFile(t, "testdata/full.yaml").ID()

	for _, input := range []string{"testdata/full-reordered.yaml", "testdata/full.json"} {
		if got := parseFile(t, input).ID(); got != want {
			t.Errorf("%s has ID %s, want the ID of full.yaml %s", input, got, want)
		}
	}
}

func TestKernelArgumentOrderChangesTheID(t *testing.T) {
	swapped := parseFile(t, "testdata/kernel-args-order.yaml")
	original, err := recipe.Parse([]byte("kernelArgs: [console=ttyS0,115200, net.ifnames=0]"))
	if err != nil {
		t.Fatal(err)
	}

	if swapped.ID() == original.ID() {
		t.Error("recipes with kernel arguments in a different order have the same ID")
	}
}

func TestParseRejectsInvalidRecipes(t *testing.T) {
	tests := []struct {
		name    string
		recipe  string
		wantErr string
	}{
		{name: "rejects an unknown field", recipe: "extension: [iscsi-tools]", wantErr: "field extension not found"},
		{name: "rejects an extension name with capitals", recipe: "extensions: [ISCSI]", wantErr: `extension name "ISCSI" is invalid`},
		{name: "rejects an extension given as an image reference", recipe: "extensions: [ghcr.io/x/y:v1]", wantErr: "is invalid"},
		{name: "rejects an empty kernel argument", recipe: "kernelArgs: ['  ']", wantErr: "kernel argument is empty"},
		{name: "rejects a kernel argument with a space inside", recipe: "kernelArgs: ['a=1 b=2']", wantErr: "contains whitespace"},
		{name: "rejects the reserved META key", recipe: "meta: [{key: 0, value: x}]", wantErr: "META key 0 is reserved"},
		{name: "rejects a META key above 255", recipe: "meta: [{key: 256, value: x}]", wantErr: "decoding recipe"},
		{name: "rejects a repeated META key", recipe: "meta: [{key: 10, value: x}, {key: 0xa, value: y}]", wantErr: "META key 0xa appears more than once"},
		{name: "rejects an overlay without a name", recipe: "overlay: {options: {a: b}}", wantErr: `overlay name "" is invalid`},
		{name: "rejects an overlay option the imager would read from a file", recipe: "overlay: {name: rpi_5, options: {a: '@/etc/shadow'}}", wantErr: "starts with @"},
		{name: "rejects an overlay option name with an equals sign", recipe: "overlay: {name: rpi_5, options: {'a=b': c}}", wantErr: `overlay option name "a=b" is invalid`},
		{name: "rejects a recipe over the size limit", recipe: strings.Repeat("#", recipe.MaxSize+1), wantErr: "the limit is"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := recipe.Parse([]byte(tt.recipe))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Parse() error = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateID(t *testing.T) {
	tests := []struct {
		name  string
		id    string
		valid bool
	}{
		{name: "accepts 64 lower-case hex digits", id: strings.Repeat("ab", 32), valid: true},
		{name: "rejects upper-case digits", id: strings.Repeat("AB", 32)},
		{name: "rejects a short prefix", id: "abcdef"},
		{name: "rejects a path", id: "../" + strings.Repeat("a", 61)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := recipe.ValidateID(tt.id); (err == nil) != tt.valid {
				t.Errorf("ValidateID(%q) = %v, want valid %v", tt.id, err, tt.valid)
			}
		})
	}
}

func parseFile(t *testing.T, path string) *recipe.Recipe {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	r, err := recipe.Parse(data)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}

	return r
}
