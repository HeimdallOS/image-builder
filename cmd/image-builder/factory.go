// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/factory/schematic"
)

var schematicIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fetchTimeout bounds the download of a schematic from an Image Factory.
const fetchTimeout = 30 * time.Second

func factoryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "factory",
		Short: "Work with Image Factory schematics",
	}

	cmd.AddCommand(factoryIDCommand(), migrateCommand())

	return cmd
}

func factoryIDCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "id <schematic.yaml>|-",
		Short: "Print the Image Factory ID of a schematic without contacting any service",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := readInput(args[0], factory.MaxSize)
			if err != nil {
				return err
			}

			s, err := schematic.Unmarshal(data)
			if err != nil {
				return fmt.Errorf("schematic %s: %w", args[0], err)
			}

			id, err := s.ID()
			if err != nil {
				return err
			}

			fmt.Fprintln(cmd.OutOrStdout(), id)

			return nil
		},
	}
}

type migrateFlags struct {
	version      string
	host         string
	factoryURL   string
	catalogPath  string
	architecture string
}

func migrateCommand() *cobra.Command {
	var f migrateFlags

	cmd := &cobra.Command{
		Use:   "migrate <schematic-id>|<schematic.yaml>|-",
		Short: "Print the recipe and the installer image that replace an Image Factory schematic",
		Long: `migrate translates an Image Factory schematic into an image recipe and prints
the recipe ID and the installer image reference for talosctl upgrade.

Given a schematic ID, it downloads the schematic from --factory-url and checks
that its content hashes to that ID. Given a file, it reads the schematic from
there. It fails when the extension catalog has no build of an extension of the
schematic for --version.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return migrate(cmd.Context(), cmd.OutOrStdout(), args[0], &f)
		},
	}

	fs := cmd.Flags()
	fs.StringVar(&f.version, "version", "", "HeimdallOS version to upgrade to, such as v1.15.0-heimdall.2 (required)")
	fs.StringVar(&f.host, "image-builder", "", "host name of your image-builder service, such as images.example.com (required)")
	fs.StringVar(&f.factoryURL, "factory-url", "https://factory.talos.dev", "Image Factory to download a schematic from when the argument is an ID")
	fs.StringVar(&f.catalogPath, "catalog", "", "extension catalog to use instead of the embedded one")
	fs.StringVar(&f.architecture, "arch", "amd64", "architecture of the nodes: amd64 or arm64")

	return cmd
}

func migrate(ctx context.Context, out io.Writer, arg string, f *migrateFlags) error {
	if f.version == "" || f.host == "" {
		return errors.New("set --version to the HeimdallOS version and --image-builder to the host of your image-builder service")
	}

	cat, err := loadCatalog(f.catalogPath)
	if err != nil {
		return err
	}

	data, err := readSchematic(ctx, arg, f.factoryURL)
	if err != nil {
		return err
	}

	e, err := factory.Prepare(data, cat)
	if err != nil {
		return err
	}

	if schematicIDPattern.MatchString(arg) && e.ID != arg {
		return fmt.Errorf("the schematic that %s returned for %s hashes to %s; it is not the schematic you asked for", f.factoryURL, arg, e.ID)
	}

	if _, err := cat.Resolve(e.Translation.Recipe, f.version, f.architecture); err != nil {
		return fmt.Errorf("schematic %s cannot be built for %s: %w", e.ID, f.version, err)
	}

	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(f.host, "https://"), "http://"), "/")
	installer := fmt.Sprintf("%s/installer/%s:%s", host, e.RecipeID, f.version)

	fmt.Fprintf(out, "schematic ID: %s\n", e.ID)
	fmt.Fprintf(out, "recipe ID:    %s\n", e.RecipeID)
	fmt.Fprintf(out, "recipe:       %s\n", e.Translation.Recipe.CanonicalJSON())
	fmt.Fprintf(out, "installer:    %s\n", installer)
	fmt.Fprintf(out, "upgrade with: talosctl upgrade --nodes <node> --image %s\n", installer)
	fmt.Fprintf(out, "\nAfter the schematic is posted to the service, %s/installer/%s:%s names the same image.\n", host, e.ID, f.version)

	return nil
}

// readSchematic reads a schematic from a file, from standard input, or by
// ID from an Image Factory.
func readSchematic(ctx context.Context, arg, factoryURL string) ([]byte, error) {
	if _, err := os.Stat(arg); err == nil || arg == "-" || !schematicIDPattern.MatchString(arg) {
		return readInput(arg, factory.MaxSize)
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	url := strings.TrimSuffix(factoryURL, "/") + "/schematics/" + arg

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("downloading schematic %s: %w", arg, err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading schematic %s from %s: %w", arg, factoryURL, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, factory.MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("downloading schematic %s from %s: %w", arg, factoryURL, err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading schematic %s from %s: %s: %s", arg, factoryURL, resp.Status, strings.TrimSpace(string(data)))
	}

	return data, nil
}

// readInput reads a file, or standard input for "-", up to limit bytes.
func readInput(path string, limit int64) ([]byte, error) {
	var (
		data []byte
		err  error
	)

	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	} else {
		data, err = os.ReadFile(path)
	}

	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	return data, nil
}
