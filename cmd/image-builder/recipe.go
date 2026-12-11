// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/HeimdallOS/image-builder/recipe"
)

func recipeCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recipe",
		Short: "Work with image recipes",
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "id <recipe.yaml>|-",
		Short: "Print the ID of a recipe without building anything",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := readRecipe(args[0])
			if err != nil {
				return err
			}

			fmt.Fprintln(cmd.OutOrStdout(), r.ID())

			return nil
		},
	})

	return cmd
}

func readRecipe(path string) (*recipe.Recipe, error) {
	var (
		data []byte
		err  error
	)

	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, recipe.MaxSize+1))
	} else {
		data, err = os.ReadFile(path)
	}

	if err != nil {
		return nil, fmt.Errorf("reading recipe %s: %w", path, err)
	}

	r, err := recipe.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("recipe %s: %w", path, err)
	}

	return r, nil
}
