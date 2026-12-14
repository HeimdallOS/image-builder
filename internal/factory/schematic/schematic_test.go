// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package schematic_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/HeimdallOS/image-builder/internal/factory/schematic"
)

// factoryResponse is one answer of POST /schematics on factory.talos.dev,
// recorded in testdata/factory-responses.json.
type factoryResponse struct {
	ID        string `json:"id"`
	Schematic string `json:"schematic"`
	Error     string `json:"error"`
}

func loadResponses(t *testing.T) map[string]factoryResponse {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", "factory-responses.json"))
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Cases map[string]factoryResponse `json:"cases"`
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}

	if len(doc.Cases) == 0 {
		t.Fatal("testdata/factory-responses.json has no cases")
	}

	return doc.Cases
}

// TestIDsMatchThePublicImageFactory checks every recorded input: the
// canonical encoding and the ID must be byte for byte what
// factory.talos.dev returned, and an input it refused must be refused.
func TestIDsMatchThePublicImageFactory(t *testing.T) {
	for file, want := range loadResponses(t) {
		t.Run(file, func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Fatal(err)
			}

			s, err := schematic.Unmarshal(input)
			if want.Error != "" {
				if err == nil {
					t.Fatalf("the Image Factory refused this input with %q, Unmarshal accepted it", want.Error)
				}

				return
			}

			if err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}

			canonical, err := s.Marshal()
			if err != nil {
				t.Fatal(err)
			}

			if string(canonical) != want.Schematic {
				t.Errorf("canonical form differs\n got: %q\nwant: %q", canonical, want.Schematic)
			}

			id, err := s.ID()
			if err != nil {
				t.Fatal(err)
			}

			if id != want.ID {
				t.Errorf("ID = %s, the Image Factory returned %s", id, want.ID)
			}
		})
	}
}

func TestTheCanonicalFormHasTheSameID(t *testing.T) {
	for file, want := range loadResponses(t) {
		if want.Error != "" {
			continue
		}

		t.Run(file, func(t *testing.T) {
			s, err := schematic.Unmarshal([]byte(want.Schematic))
			if err != nil {
				t.Fatal(err)
			}

			id, err := s.ID()
			if err != nil {
				t.Fatal(err)
			}

			if id != want.ID {
				t.Errorf("re-reading the canonical form gave ID %s, want %s", id, want.ID)
			}
		})
	}
}

func TestUnmarshalRejectsWhatTheImageFactoryRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown field":       "customization: {foo: 1}",
		"unknown bootloader":  "customization: {bootloader: auto}",
		"META key above 255":  "customization: {meta: [{key: 256, value: x}]}",
		"extensions not list": "customization: {systemExtensions: {officialExtensions: x}}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := schematic.Unmarshal([]byte(doc)); err == nil {
				t.Errorf("Unmarshal(%q) succeeded, want an error", doc)
			}
		})
	}
}
