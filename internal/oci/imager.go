// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package oci

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// imagerCacheTTL bounds how long a resolved imager digest is reused. A
// release tag does not move, but a rebuilt test image may.
const imagerCacheTTL = 10 * time.Minute

// Imagers finds imager images in a repository such as
// ghcr.io/heimdallos/imager, one tag per HeimdallOS version.
type Imagers struct {
	repository string

	mu    sync.Mutex
	cache map[string]cachedImager
}

type cachedImager struct {
	imager  service.Imager
	expires time.Time
}

// NewImagers returns a resolver for the imager repository.
func NewImagers(repository string) *Imagers {
	return &Imagers{repository: repository, cache: map[string]cachedImager{}}
}

// Resolve pins the imager of a version by digest and finds the value of
// SOURCE_DATE_EPOCH for builds with it: the one the image sets, or else the
// time the image was created, so that every build with the same imager
// uses the same timestamps.
func (i *Imagers) Resolve(ctx context.Context, version string) (service.Imager, error) {
	i.mu.Lock()
	cached, ok := i.cache[version]
	i.mu.Unlock()

	if ok && time.Now().Before(cached.expires) {
		return cached.imager, nil
	}

	imager, err := i.resolve(ctx, version)
	if err != nil {
		return service.Imager{}, err
	}

	i.mu.Lock()
	i.cache[version] = cachedImager{imager: imager, expires: time.Now().Add(imagerCacheTTL)}
	i.mu.Unlock()

	return imager, nil
}

func (i *Imagers) resolve(ctx context.Context, version string) (service.Imager, error) {
	tag, err := name.NewTag(i.repository + ":" + version)
	if err != nil {
		return service.Imager{}, fmt.Errorf("%w: version %q is not a valid tag: %w", service.ErrInvalid, version, err)
	}

	desc, err := remote.Head(tag, remoteOptions(ctx)...)
	if err != nil {
		return service.Imager{}, fmt.Errorf("HeimdallOS %s has no imager image %s: %w", version, tag, wrapNotFound(err))
	}

	pinned := tag.Digest(desc.Digest.String())

	img, err := remote.Image(pinned, append(remoteOptions(ctx), remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))...)
	if err != nil {
		return service.Imager{}, fmt.Errorf("reading imager %s: %w", pinned, err)
	}

	cfg, err := img.ConfigFile()
	if err != nil {
		return service.Imager{}, fmt.Errorf("reading the config of imager %s: %w", pinned, err)
	}

	return service.Imager{Image: pinned.String(), SourceDateEpoch: sourceDateEpoch(cfg)}, nil
}

func sourceDateEpoch(cfg *v1.ConfigFile) int64 {
	for _, env := range cfg.Config.Env {
		if value, ok := strings.CutPrefix(env, "SOURCE_DATE_EPOCH="); ok {
			if epoch, err := strconv.ParseInt(value, 10, 64); err == nil {
				return epoch
			}
		}
	}

	return cfg.Created.Unix()
}
