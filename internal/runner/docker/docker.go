// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Package docker runs the imager with docker run on the machine where the
// service runs. It serves the end-to-end test and installations without
// Kubernetes.
package docker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/HeimdallOS/image-builder/internal/service"
)

// removeTimeout bounds the removal of a container whose build was
// cancelled.
const removeTimeout = 30 * time.Second

// Runner starts one container per build.
type Runner struct {
	// SecureBootDir holds the Secure Boot keys; empty disables Secure Boot.
	SecureBootDir string
}

// Run runs the imager and leaves its output in outDir.
func (r *Runner) Run(ctx context.Context, b service.Build, outDir string) error {
	container := "image-builder-" + b.ID

	cmd := exec.CommandContext(ctx, "docker", r.args(container, b, outDir)...)

	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	err := cmd.Run()
	if ctx.Err() != nil {
		r.remove(container)

		return fmt.Errorf("imager in container %s: %w", container, ctx.Err())
	}

	if err != nil {
		return fmt.Errorf("imager in container %s: %w\n%s", container, err, lastLines(output.String(), 20))
	}

	return nil
}

func (r *Runner) args(container string, b service.Build, outDir string) []string {
	args := []string{
		"run", "--rm", "--name", container,
		// The imager needs no root privileges, and running it as the
		// service user lets the service remove the output afterwards.
		"--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
		"-e", "SOURCE_DATE_EPOCH=" + strconv.FormatInt(b.SourceDateEpoch, 10),
		"-v", outDir + ":/out",
	}

	if b.SecureBoot {
		args = append(args, "-v", r.SecureBootDir+":/secureboot:ro")
	}

	return append(append(args, b.Imager), b.Args...)
}

// remove deletes the container of a cancelled build; docker run does not
// stop it when the client process ends.
func (r *Runner) remove(container string) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()

	_ = exec.CommandContext(ctx, "docker", "rm", "-f", container).Run() // the container may already be gone
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")

	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
