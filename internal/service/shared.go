// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"context"
	"fmt"
)

// flight is a build that one or more requests wait for.
type flight struct {
	done chan struct{}
	err  error
}

// shared runs fn once for every key that is not already running and waits
// for it until ctx ends. fn runs on the service context with the build
// timeout, not on ctx, so a client that disconnects or stops waiting does
// not cancel a build that others may need.
func (s *Service) shared(ctx context.Context, key string, fn func(context.Context) error) error {
	s.mu.Lock()

	f, running := s.inflight[key]
	if !running {
		f = &flight{done: make(chan struct{})}
		s.inflight[key] = f

		s.wg.Add(1)

		go s.fly(key, f, fn)
	}

	s.mu.Unlock()

	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return fmt.Errorf("%w: %s", ErrStillBuilding, key)
	}
}

func (s *Service) fly(key string, f *flight, fn func(context.Context) error) {
	defer s.wg.Done()

	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.BuildTimeout)
	defer cancel()

	f.err = fn(ctx)

	s.mu.Lock()
	delete(s.inflight, key)
	s.mu.Unlock()

	close(f.done)
}
