// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package signing signs artefacts with the cosign command-line tool.
package signing

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Cosign signs files and images by running cosign.
//
// With a key, signatures stay private: nothing is written to the public
// transparency log, because an internal service should not publish which
// images it builds. Without a key, cosign signs keylessly with the identity
// of the environment, such as the OIDC token of a CI job, and records the
// signature in the public transparency log.
type Cosign struct {
	binary string
	// keyPath is the cosign private key; empty means keyless. The key
	// password comes from the COSIGN_PASSWORD environment variable.
	keyPath string
}

// NewKeyed returns a signer that uses the private key at keyPath.
func NewKeyed(binary, keyPath string) *Cosign {
	return &Cosign{binary: binary, keyPath: keyPath}
}

// NewKeyless returns a signer that uses the identity of the environment.
func NewKeyless(binary string) *Cosign {
	return &Cosign{binary: binary}
}

// SignFile writes a Sigstore bundle with the signature of the file to
// bundlePath. cosign verify-blob --bundle checks it.
func (c *Cosign) SignFile(ctx context.Context, path, bundlePath string) error {
	return c.run(ctx, append(c.args("sign-blob"), "--bundle", bundlePath, path)...)
}

// SignImage signs an image reference pinned by digest and pushes the
// signature to the registry of the image.
func (c *Cosign) SignImage(ctx context.Context, ref string) error {
	return c.run(ctx, append(c.args("sign"), ref)...)
}

func (c *Cosign) args(command string) []string {
	args := []string{command, "--yes"}

	if c.keyPath != "" {
		args = append(args, "--key", c.keyPath, "--use-signing-config=false", "--tlog-upload=false")
	}

	return args
}

func (c *Cosign) run(ctx context.Context, args ...string) error {
	var output bytes.Buffer

	cmd := exec.CommandContext(ctx, c.binary, args...)
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cosign %s: %w: %s", args[0], err, strings.TrimSpace(output.String()))
	}

	return nil
}
