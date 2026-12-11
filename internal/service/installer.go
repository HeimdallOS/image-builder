// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/mod/semver"

	"github.com/HeimdallOS/image-builder/recipe"
)

// InstallerTag is the tag of the installer index for a recipe and version
// in the installer repository.
func InstallerTag(recipeID, version string) string {
	return recipeID + "-" + version
}

// Installer makes sure that the installer index of the recipe and version
// is in the registry, building the installer for every configured
// architecture if it is not, and returns the index digest.
func (s *Service) Installer(ctx context.Context, recipeID, version string) (string, error) {
	if err := recipe.ValidateID(recipeID); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if !semver.IsValid(version) {
		return "", fmt.Errorf("%w: version %q is not a HeimdallOS version such as v1.15.0", ErrInvalid, version)
	}

	tag := InstallerTag(recipeID, version)

	digest, err := s.cfg.Registry.Digest(ctx, tag)
	if err == nil {
		s.metrics.cacheHits.WithLabelValues("installer-index").Inc()

		return digest, nil
	}

	if !errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("looking up installer %s: %w", tag, err)
	}

	if _, err := s.Recipe(ctx, recipeID); err != nil {
		return "", err
	}

	if err := s.shared(ctx, "installer/"+tag, func(ctx context.Context) error {
		return s.buildInstallerIndex(ctx, recipeID, version)
	}); err != nil {
		return "", err
	}

	return s.cfg.Registry.Digest(ctx, tag)
}

// buildInstallerIndex builds the installer for each architecture and
// pushes an index of them, so that a node of any architecture pulls the
// right image from one tag.
func (s *Service) buildInstallerIndex(ctx context.Context, recipeID, version string) error {
	tag := InstallerTag(recipeID, version)
	archTags := make([]string, 0, len(s.cfg.InstallerArches))

	for _, arch := range s.cfg.InstallerArches {
		req := Request{RecipeID: recipeID, Version: version, Kind: "installer", Arch: arch}

		if _, err := s.Image(ctx, req); err != nil {
			return err
		}

		archTags = append(archTags, archTag(tag, arch))
	}

	digest, err := s.cfg.Registry.PushIndex(ctx, tag, archTags)
	if err != nil {
		return fmt.Errorf("pushing installer index %s: %w", tag, err)
	}

	return s.signImage(ctx, digest)
}

// pushInstaller pushes the installer tarball of one architecture and signs
// it.
func (s *Service) pushInstaller(ctx context.Context, req Request, tarball string) (string, error) {
	tag := archTag(InstallerTag(req.RecipeID, req.Version), req.Arch)

	digest, err := s.cfg.Registry.PushTarball(ctx, tarball, tag)
	if err != nil {
		return "", fmt.Errorf("pushing installer %s: %w", tag, err)
	}

	return digest, s.signImage(ctx, digest)
}

func (s *Service) signImage(ctx context.Context, digest string) error {
	if s.cfg.Signer == nil {
		return nil
	}

	ref := s.cfg.Registry.Reference(digest)

	if err := s.cfg.Signer.SignImage(ctx, ref); err != nil {
		return fmt.Errorf("signing %s: %w", ref, err)
	}

	return nil
}

func archTag(tag, arch string) string {
	return tag + "-" + arch
}
