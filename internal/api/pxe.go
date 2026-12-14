// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// maxCmdlineSize bounds the kernel command line read from the store.
const maxCmdlineSize = 64 << 10

// getPXE serves an iPXE script that boots the kernel and the initramfs of
// a recipe. It builds the three parts first, so that iPXE does not wait
// for a build in the middle of a download.
func (s *Server) getPXE(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.requestWait)
	defer cancel()

	cmdline, err := s.buildBootParts(ctx, imageRequest(r, ""))
	if err != nil {
		s.fail(w, err)

		return
	}

	query := url.Values{"arch": {queryOr(r, "arch", "amd64")}, "platform": {queryOr(r, "platform", "metal")}}.Encode()
	base := fmt.Sprintf("%s/image/%s/%s", s.baseURL(r), r.PathValue("id"), r.PathValue("version"))

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// initrd= names the initramfs for kernels booted through UEFI, which
	// find it by name rather than by position.
	fmt.Fprintf(w, "#!ipxe\nkernel %s/kernel?%s initrd=initramfs.xz %s\ninitrd --name initramfs.xz %s/initramfs?%s\nboot\n",
		base, query, cmdline, base, query)
}

// buildBootParts builds the kernel, the initramfs and the command line of
// the recipe, version, architecture and platform of base in parallel and
// returns the command line.
func (s *Server) buildBootParts(ctx context.Context, base service.Request) (string, error) {
	var cmdline string

	g, ctx := errgroup.WithContext(ctx)

	for _, kind := range []string{"kernel", "initramfs"} {
		g.Go(func() error {
			req := base
			req.Kind = kind
			_, err := s.builder.Image(ctx, req)

			return err
		})
	}

	g.Go(func() error {
		var err error
		req := base
		req.Kind = "cmdline"
		cmdline, err = s.readCmdline(ctx, req)

		return err
	})

	if err := g.Wait(); err != nil {
		return "", fmt.Errorf("preparing network boot: %w", err)
	}

	return cmdline, nil
}

func (s *Server) readCmdline(ctx context.Context, req service.Request) (string, error) {
	art, err := s.builder.Image(ctx, req)
	if err != nil {
		return "", err
	}

	rc, _, err := s.builder.Open(ctx, art.Key)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxCmdlineSize))
	if err != nil {
		return "", fmt.Errorf("reading the kernel command line: %w", err)
	}

	return strings.TrimSpace(string(data)), nil
}

func (s *Server) baseURL(r *http.Request) string {
	if s.publicURL != "" {
		return s.publicURL
	}

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}

	return scheme + "://" + r.Host
}
