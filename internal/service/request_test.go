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

func TestImagerArgs(t *testing.T) {
	tests := []struct {
		name string
		req  Request
		want []string
	}{
		{
			name: "a profile is passed by name",
			req:  Request{Kind: "metal", Arch: "arm64"},
			want: []string{"metal", "--arch=arm64"},
		},
		{
			name: "a part starts from the raw iso profile with the requested platform",
			req:  Request{Kind: "kernel", Arch: "amd64", Platform: "nocloud"},
			want: []string{"iso", "--platform=nocloud", "--arch=amd64", "--output-kind=kernel"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.req.imagerArgs(); !slices.Equal(got, tt.want) {
				t.Errorf("imagerArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
