// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package oci talks to container registries: it pushes installer images,
// reads them back for the installer endpoint and finds imager images.
package oci

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// Repository is the repository that holds the installer images, such as
// registry.example.com/heimdallos/installer.
type Repository struct {
	repo    name.Repository
	options []name.Option
}

// NewRepository parses the repository name. Insecure allows a registry
// that serves plain HTTP, such as a registry inside the cluster.
func NewRepository(repository string, insecure bool) (*Repository, error) {
	var options []name.Option
	if insecure {
		options = append(options, name.Insecure)
	}

	repo, err := name.NewRepository(repository, options...)
	if err != nil {
		return nil, fmt.Errorf("parsing installer repository %q: %w", repository, err)
	}

	return &Repository{repo: repo, options: options}, nil
}

func remoteOptions(ctx context.Context) []remote.Option {
	return []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain)}
}

// Reference returns the reference of a tag or a digest in the repository.
func (r *Repository) Reference(tagOrDigest string) string {
	if isDigest(tagOrDigest) {
		return r.repo.Digest(tagOrDigest).String()
	}

	return r.repo.Tag(tagOrDigest).String()
}

func (r *Repository) ref(tagOrDigest string) (name.Reference, error) {
	ref, err := name.ParseReference(r.Reference(tagOrDigest), r.options...)
	if err != nil {
		return nil, fmt.Errorf("parsing reference %q: %w", tagOrDigest, err)
	}

	return ref, nil
}

// PushTarball pushes an image tarball written by the imager and returns
// the manifest digest.
func (r *Repository) PushTarball(ctx context.Context, path, tag string) (string, error) {
	img, err := tarball.ImageFromPath(path, nil)
	if err != nil {
		return "", fmt.Errorf("reading image tarball %s: %w", path, err)
	}

	ref, err := r.ref(tag)
	if err != nil {
		return "", err
	}

	if err := remote.Write(ref, img, remoteOptions(ctx)...); err != nil {
		return "", fmt.Errorf("pushing %s: %w", ref, err)
	}

	digest, err := img.Digest()
	if err != nil {
		return "", fmt.Errorf("computing the digest of %s: %w", ref, err)
	}

	return digest.String(), nil
}

// PushIndex pushes an index of the images under the given tags, with the
// platform of each image, and returns its digest.
func (r *Repository) PushIndex(ctx context.Context, tag string, manifestTags []string) (string, error) {
	index := v1.ImageIndex(empty.Index)

	for _, manifestTag := range manifestTags {
		img, err := r.image(ctx, manifestTag)
		if err != nil {
			return "", err
		}

		addendum, err := indexAddendum(img)
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", manifestTag, err)
		}

		index = mutate.AppendManifests(index, addendum)

		// Docker clients expect a Docker manifest list around Docker
		// manifests, so the index follows the type of its images.
		if addendum.MediaType == types.DockerManifestSchema2 {
			index = mutate.IndexMediaType(index, types.DockerManifestList)
		}
	}

	ref, err := r.ref(tag)
	if err != nil {
		return "", err
	}

	if err := remote.WriteIndex(ref, index, remoteOptions(ctx)...); err != nil {
		return "", fmt.Errorf("pushing index %s: %w", ref, err)
	}

	digest, err := index.Digest()
	if err != nil {
		return "", fmt.Errorf("computing the digest of index %s: %w", ref, err)
	}

	return digest.String(), nil
}

func (r *Repository) image(ctx context.Context, tag string) (v1.Image, error) {
	ref, err := r.ref(tag)
	if err != nil {
		return nil, err
	}

	img, err := remote.Image(ref, remoteOptions(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("reading image %s: %w", ref, wrapNotFound(err))
	}

	return img, nil
}

func indexAddendum(img v1.Image) (mutate.IndexAddendum, error) {
	cfg, err := img.ConfigFile()
	if err != nil {
		return mutate.IndexAddendum{}, fmt.Errorf("reading image config: %w", err)
	}

	mediaType, err := img.MediaType()
	if err != nil {
		return mutate.IndexAddendum{}, fmt.Errorf("reading manifest media type: %w", err)
	}

	return mutate.IndexAddendum{
		Add: img,
		Descriptor: v1.Descriptor{
			MediaType: mediaType,
			Platform:  &v1.Platform{OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant},
		},
	}, nil
}

// Digest returns the digest of a tag. The error wraps service.ErrNotFound
// when the tag does not exist.
func (r *Repository) Digest(ctx context.Context, tag string) (string, error) {
	ref, err := r.ref(tag)
	if err != nil {
		return "", err
	}

	desc, err := remote.Head(ref, remoteOptions(ctx)...)
	if err != nil {
		return "", fmt.Errorf("looking up %s: %w", ref, wrapNotFound(err))
	}

	return desc.Digest.String(), nil
}

// Manifest is a manifest as the registry stored it.
type Manifest struct {
	Body      []byte
	MediaType string
	Digest    string
}

// Manifest reads a manifest or an index by tag or digest.
func (r *Repository) Manifest(ctx context.Context, tagOrDigest string) (*Manifest, error) {
	ref, err := r.ref(tagOrDigest)
	if err != nil {
		return nil, err
	}

	desc, err := remote.Get(ref, remoteOptions(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("reading manifest %s: %w", ref, wrapNotFound(err))
	}

	return &Manifest{Body: desc.Manifest, MediaType: string(desc.MediaType), Digest: desc.Digest.String()}, nil
}

// Blob opens a blob of the repository by digest.
func (r *Repository) Blob(ctx context.Context, digest string) (io.ReadCloser, int64, error) {
	ref, err := name.NewDigest(r.repo.Name()+"@"+digest, r.options...)
	if err != nil {
		return nil, 0, fmt.Errorf("parsing blob digest %q: %w", digest, err)
	}

	layer, err := remote.Layer(ref, remoteOptions(ctx)...)
	if err != nil {
		return nil, 0, fmt.Errorf("reading blob %s: %w", ref, err)
	}

	size, err := layer.Size()
	if err != nil {
		return nil, 0, fmt.Errorf("reading the size of blob %s: %w", ref, wrapNotFound(err))
	}

	rc, err := layer.Compressed()
	if err != nil {
		return nil, 0, fmt.Errorf("reading blob %s: %w", ref, wrapNotFound(err))
	}

	return rc, size, nil
}

func isDigest(s string) bool {
	_, err := v1.NewHash(s)

	return err == nil
}

// wrapNotFound marks a 404 from the registry with service.ErrNotFound.
func wrapNotFound(err error) error {
	var terr *transport.Error
	if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %w", service.ErrNotFound, err)
	}

	return err
}
