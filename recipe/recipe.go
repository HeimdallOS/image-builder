// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package recipe parses image recipes, brings them to their canonical form
// and computes their IDs.
//
// A recipe describes a custom HeimdallOS image without naming a version:
// system extensions by name, extra kernel arguments, a board overlay and
// META values. The SHA-256 hash of the canonical form is the recipe ID, so
// two recipes that build the same image have the same ID however they were
// written.
package recipe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v4"
)

// MaxSize is the largest recipe document that Parse accepts, in bytes.
const MaxSize = 64 << 10

// Recipe is a parsed and normalised image recipe.
//
// The fields are declared in alphabetical order of their JSON names, and
// encoding/json writes struct fields in declaration order, so the JSON
// encoding of a normalised Recipe has sorted keys. Every field is optional;
// an empty field is left out of the canonical form, which keeps existing
// IDs stable when a field is added later.
type Recipe struct {
	// Extensions are system extension names from the catalog, sorted and
	// without duplicates.
	Extensions []string `json:"extensions,omitempty" yaml:"extensions,omitempty"`
	// KernelArgs are appended to the default kernel command line in this
	// order; the order matters because the last value of a repeated
	// argument wins.
	KernelArgs []string `json:"kernelArgs,omitempty" yaml:"kernelArgs,omitempty"`
	// Meta are values written to the META partition, sorted by key.
	Meta []MetaValue `json:"meta,omitempty" yaml:"meta,omitempty"`
	// Overlay is the board overlay, if any.
	Overlay *Overlay `json:"overlay,omitempty" yaml:"overlay,omitempty"`
}

// Overlay selects a board overlay from the catalog and the options passed
// to it.
type Overlay struct {
	Name    string            `json:"name" yaml:"name"`
	Options map[string]string `json:"options,omitempty" yaml:"options,omitempty"`
}

// MetaValue is one value for the META partition. Key 0 is reserved.
type MetaValue struct {
	Key   uint8  `json:"key" yaml:"key"`
	Value string `json:"value" yaml:"value"`
}

var (
	extensionNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	optionNamePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	idPattern            = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Parse decodes a recipe from YAML or JSON, validates it and normalises it.
// Unknown fields are an error, so that a misspelt field is reported
// instead of being ignored.
func Parse(data []byte) (*Recipe, error) {
	if len(data) > MaxSize {
		return nil, fmt.Errorf("recipe is %d bytes, the limit is %d", len(data), MaxSize)
	}

	var r Recipe

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	if err := decoder.Decode(&r); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decoding recipe: %w", err)
	}

	if err := r.normalise(); err != nil {
		return nil, err
	}

	return &r, nil
}

// normalise validates every field and brings it to its canonical form.
func (r *Recipe) normalise() error {
	var err error

	if r.Extensions, err = normaliseExtensions(r.Extensions); err != nil {
		return err
	}

	if r.KernelArgs, err = normaliseKernelArgs(r.KernelArgs); err != nil {
		return err
	}

	if r.Meta, err = normaliseMeta(r.Meta); err != nil {
		return err
	}

	return r.Overlay.validate()
}

func normaliseExtensions(names []string) ([]string, error) {
	for _, name := range names {
		if !extensionNamePattern.MatchString(name) {
			return nil, fmt.Errorf("extension name %q is invalid: use lower-case letters, digits and hyphens", name)
		}
	}

	sorted := slices.Clone(names)
	slices.Sort(sorted)

	return emptyToNil(slices.Compact(sorted)), nil
}

func normaliseKernelArgs(args []string) ([]string, error) {
	normalised := make([]string, 0, len(args))

	for _, arg := range args {
		arg = strings.TrimSpace(arg)

		if arg == "" {
			return nil, errors.New("kernel argument is empty")
		}

		if strings.IndexFunc(arg, unicode.IsSpace) >= 0 {
			return nil, fmt.Errorf("kernel argument %q contains whitespace: list each argument separately", arg)
		}

		normalised = append(normalised, arg)
	}

	return emptyToNil(normalised), nil
}

func normaliseMeta(values []MetaValue) ([]MetaValue, error) {
	sorted := slices.Clone(values)
	slices.SortStableFunc(sorted, func(a, b MetaValue) int { return int(a.Key) - int(b.Key) })

	for i, v := range sorted {
		if v.Key == 0 {
			return nil, errors.New("META key 0 is reserved: use a key from 1 to 255")
		}

		if i > 0 && sorted[i-1].Key == v.Key {
			return nil, fmt.Errorf("META key 0x%x appears more than once", v.Key)
		}
	}

	return emptyToNil(sorted), nil
}

func (o *Overlay) validate() error {
	if o == nil {
		return nil
	}

	if !extensionNamePattern.MatchString(strings.ReplaceAll(o.Name, "_", "-")) {
		return fmt.Errorf("overlay name %q is invalid: use lower-case letters, digits, hyphens and underscores", o.Name)
	}

	for name, value := range o.Options {
		if !optionNamePattern.MatchString(name) {
			return fmt.Errorf("overlay option name %q is invalid: use letters, digits, dots, hyphens and underscores", name)
		}

		// The imager reads an option value that starts with @ from a file.
		if strings.HasPrefix(value, "@") {
			return fmt.Errorf("overlay option %q starts with @, which the imager would read as a file name", name)
		}
	}

	if len(o.Options) == 0 {
		o.Options = nil
	}

	return nil
}

func emptyToNil[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}

	return s
}

// CanonicalJSON returns the canonical form of the recipe: JSON with sorted
// keys, without whitespace and without empty fields. HTML characters are
// not escaped, so the bytes are what a reader of the recipe expects.
func (r *Recipe) CanonicalJSON() []byte {
	var buf bytes.Buffer

	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)

	// Encoding a struct of strings, numbers and string maps cannot fail.
	if err := encoder.Encode(r); err != nil {
		return nil
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// ID returns the recipe ID: the SHA-256 hash of the canonical form as 64
// lower-case hexadecimal digits.
func (r *Recipe) ID() string {
	sum := sha256.Sum256(r.CanonicalJSON())

	return hex.EncodeToString(sum[:])
}

// ValidateID reports whether id has the form of a recipe ID.
func ValidateID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("recipe ID %q is invalid: it must be 64 lower-case hexadecimal digits", id)
	}

	return nil
}
