// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

// Command image-builder builds HeimdallOS images from image recipes. It
// runs the service, uploads build output from a build Job, and computes
// recipe IDs.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	root := &cobra.Command{
		Use:           "image-builder",
		Short:         "Build HeimdallOS images from image recipes",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(serveCommand(), uploadCommand(), recipeCommand(), factoryCommand())

	err := root.ExecuteContext(ctx)
	stop()

	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
