// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/HeimdallOS/image-builder/internal/upload"
)

// uploadTimeout bounds the upload of the largest images over the cluster
// network.
const uploadTimeout = 30 * time.Minute

func uploadCommand() *cobra.Command {
	var dir, url string

	cmd := &cobra.Command{
		Use:    "upload",
		Short:  "Send the output of a build Job to the service (runs inside the Job)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token := os.Getenv("UPLOAD_TOKEN")
			if token == "" {
				return errors.New("UPLOAD_TOKEN is not set; this command runs inside a build Job")
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), uploadTimeout)
			defer cancel()

			return upload.Send(ctx, url, token, dir)
		},
	}

	cmd.Flags().StringVar(&dir, "dir", "/out", "directory with the imager output")
	cmd.Flags().StringVar(&url, "url", "", "upload endpoint of the service")

	return cmd
}
