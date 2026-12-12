// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"slices"
	"testing"

	"github.com/HeimdallOS/image-builder/recipe"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

func TestSupportedDropsWhatTheImagerRejects(t *testing.T) {
	plan := catalog.Plan{
		ExtensionImages: []string{"ghcr.io/example/ext@sha256:00"},
		KernelArgs:      []string{"console=ttyS0"},
		Meta:            []recipe.MetaValue{{Key: 10, Value: "x"}},
	}

	tests := []struct {
		kind       string
		kernelArgs bool
		meta       bool
	}{
		{kind: "iso", kernelArgs: true, meta: true},
		{kind: "metal", kernelArgs: true, meta: true},
		{kind: "cmdline", kernelArgs: true, meta: true},
		{kind: "kernel"},
		{kind: "initramfs"},
		{kind: "installer", kernelArgs: true},
		{kind: "secureboot-installer", kernelArgs: true},
	}

	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			got := Request{Kind: tt.kind, Platform: "metal"}.supported(plan)

			if !slices.Equal(got.ExtensionImages, plan.ExtensionImages) {
				t.Errorf("extensions = %v, want them kept", got.ExtensionImages)
			}

			if (len(got.KernelArgs) > 0) != tt.kernelArgs {
				t.Errorf("kernel args = %v, want kept: %v", got.KernelArgs, tt.kernelArgs)
			}

			if (len(got.Meta) > 0) != tt.meta {
				t.Errorf("meta = %v, want kept: %v", got.Meta, tt.meta)
			}
		})
	}
}
