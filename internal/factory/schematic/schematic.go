// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package schematic reads Image Factory schematics and computes their IDs.
//
// This file is derived from pkg/schematic/schematic.go of
// siderolabs/image-factory at commit 3877f98c9b4f8bb613f6d6071ddbc33afe38eb54,
// and the BootloaderKind values from pkg/machinery/imager/imageropts of
// Talos, both under the Mozilla Public License 2.0. It stays under that
// license, apart from the Apache-2.0 code of image-builder. The field order
// and the YAML tags of the types below are the canonical form of a
// schematic: its ID is the SHA-256 hash of their YAML encoding, so any
// change to them changes every schematic ID.
package schematic

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"go.yaml.in/yaml/v4"
)

// Schematic is an image customisation in the format of the Image Factory.
type Schematic struct {
	// Owner exists only in Sidero's Enterprise edition. It is part of the
	// format so that a schematic which sets it is decoded and rejected with
	// a clear message instead of an unknown-field error.
	Owner         string        `yaml:"owner,omitempty"`
	Overlay       Overlay       `yaml:"overlay,omitempty"`
	Customization Customization `yaml:"customization"`
}

// Customization lists what a schematic changes in the image.
type Customization struct {
	EmbeddedMachineConfiguration string                  `yaml:"embeddedMachineConfiguration,omitempty"`
	ExtraKernelArgs              []string                `yaml:"extraKernelArgs,omitempty"`
	Meta                         []MetaValue             `yaml:"meta,omitempty"`
	SystemExtensions             SystemExtensions        `yaml:"systemExtensions,omitempty"`
	Bootloader                   BootloaderKind          `yaml:"bootloader,omitempty"`
	SecureBoot                   SecureBootCustomization `yaml:"secureboot,omitempty"`
	DiskImage                    DiskImageCustomization  `yaml:"diskImage,omitempty"`
}

// MetaValue is one initial value of the META partition.
type MetaValue struct {
	Key   uint8  `yaml:"key"`
	Value string `yaml:"value"`
}

// SystemExtensions lists the extensions of the image.
type SystemExtensions struct {
	// OfficialExtensions are names such as siderolabs/iscsi-tools.
	OfficialExtensions []string `yaml:"officialExtensions,omitempty"`
}

// Overlay is the board overlay of the image.
type Overlay struct {
	Image   string         `yaml:"image"`
	Name    string         `yaml:"name"`
	Options map[string]any `yaml:"options,omitempty"`
}

// SecureBootCustomization holds the options of Secure Boot images.
type SecureBootCustomization struct {
	EnrollKeys                   string `yaml:"enrollKeys,omitempty"`
	IncludeWellKnownCertificates bool   `yaml:"includeWellKnownCertificates,omitempty"`
}

// DiskImageCustomization holds the options of disk images.
type DiskImageCustomization struct {
	SectorSize uint `yaml:"sectorSize,omitempty"`
}

// BootloaderKind selects the bootloader of a disk image. The zero value
// lets the imager choose and is left out of the encoding.
type BootloaderKind int

// The bootloaders, in the order that gives them their numeric values.
const (
	BootloaderNone BootloaderKind = iota
	BootloaderDualBoot
	BootloaderSDBoot
	BootloaderGrub
)

var bootloaderNames = []string{"none", "dual-boot", "sd-boot", "grub"}

// String returns the name of the bootloader as it is written in a
// schematic.
func (k BootloaderKind) String() string {
	if k < 0 || int(k) >= len(bootloaderNames) {
		return fmt.Sprintf("BootloaderKind(%d)", int(k))
	}

	return bootloaderNames[k]
}

// MarshalText writes the name of the bootloader.
func (k BootloaderKind) MarshalText() ([]byte, error) {
	return []byte(k.String()), nil
}

// UnmarshalText reads the name of a bootloader.
func (k *BootloaderKind) UnmarshalText(text []byte) error {
	for i, name := range bootloaderNames {
		if string(text) == name {
			*k = BootloaderKind(i)

			return nil
		}
	}

	return fmt.Errorf("%s does not belong to BootloaderKind values", text)
}

// Unmarshal decodes a schematic from YAML or JSON. Unknown fields are an
// error, and so is an empty document.
func Unmarshal(data []byte) (*Schematic, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var s Schematic

	if err := decoder.Decode(&s); err != nil {
		return nil, fmt.Errorf("decoding schematic: %w", err)
	}

	return &s, nil
}

// Marshal returns the canonical YAML encoding of the schematic, as the
// Image Factory at factory.talos.dev writes it.
func (s *Schematic) Marshal() ([]byte, error) {
	var root yaml.Node

	if err := root.Encode(s); err != nil {
		return nil, fmt.Errorf("encoding schematic: %w", err)
	}

	quoteYAML11Booleans(&root)

	data, err := yaml.Marshal(&root)
	if err != nil {
		return nil, fmt.Errorf("encoding schematic: %w", err)
	}

	return data, nil
}

// ID returns the schematic ID: the SHA-256 hash of the canonical encoding
// as 64 lower-case hexadecimal digits.
func (s *Schematic) ID() (string, error) {
	data, err := s.Marshal()
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:]), nil
}
