// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func newImagesCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "images", Short: "Manage cached sandbox images"}
	cmd.AddCommand(
		&cobra.Command{
			Use: "list", Aliases: []string{"ls"}, Short: "List cached images", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				dirs, err := imageCacheDirs()
				if err != nil {
					return err
				}
				return listImages(cmd.OutOrStdout(), dirs)
			},
		},
		&cobra.Command{
			Use: "pull", Short: "Download the image for this CLI version", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if bundleDigest == "" {
					_, err := fmt.Fprintln(cmd.OutOrStdout(), "This build includes its guest image.")
					return err
				}
				executable, err := cliExecutable()
				if err != nil {
					return err
				}
				path, err := pullBundle(cmd.Context(), filepath.Dir(executable), cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), path)
				return err
			},
		},
		&cobra.Command{
			Use: "rm SHA256", Short: "Remove a cached image by SHA-256", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				digest := strings.ToLower(args[0])
				if !validImageDigest(digest) {
					return errors.New("provide the full SHA-256 shown by images list")
				}
				dirs, err := imageCacheDirs()
				if err != nil {
					return err
				}
				return removeImage(cmd.Context(), cmd.OutOrStdout(), dirs, digest)
			},
		},
	)
	return cmd
}

func imageCacheDirs() ([]string, error) {
	executable, err := cliExecutable()
	if err != nil {
		return nil, err
	}
	cache, err := bundleCacheDir()
	if err != nil {
		return nil, err
	}
	return []string{cache, legacyBundleDir(filepath.Dir(executable))}, nil
}

func validImageDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func listImages(output io.Writer, directories []string) error {
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "SHA256\tSIZE\tDEFAULT\tPATH")
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			digest, ok := strings.CutSuffix(entry.Name(), ".bundle")
			if !ok || !validImageDigest(digest) || !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(table, "%s\t%.1f MiB\t%t\t%s\n",
				digest, float64(info.Size())/(1<<20), digest == bundleDigest, filepath.Join(directory, entry.Name()))
		}
	}
	return table.Flush()
}

func removeImage(ctx context.Context, output io.Writer, directories []string, digest string) error {
	removed := false
	for _, directory := range directories {
		path := filepath.Join(directory, digest+".bundle")
		deleted, err := removeCachedBundle(ctx, path)
		if err != nil {
			return err
		}
		if deleted {
			removed = true
			if _, err := fmt.Fprintln(output, path); err != nil {
				return err
			}
		}
	}
	if !removed {
		return fmt.Errorf("no cached image with SHA-256 %s", digest)
	}
	return nil
}

func removeCachedBundle(ctx context.Context, path string) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	unlock, err := lockBundle(ctx, path)
	if err != nil {
		return false, err
	}
	defer unlock()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}
