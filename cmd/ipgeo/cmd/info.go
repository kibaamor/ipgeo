package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/downloader"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
)

var (
	version   = "dev"
	gitCommit = "unknown"
	buildDate = "unknown"
)

func newInfoCmd(ctx context.Context, cfg *config.Config) *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show version and configuration information",
		RunE: func(_ *cobra.Command, _ []string) error {
			fmt.Printf("Version:    %s\n", version)
			fmt.Printf("Commit:     %s\n", gitCommit)
			fmt.Printf("Build Date: %s\n", buildDate)
			fmt.Println("License:    Apache License 2.0")
			fmt.Printf("Home Dir:   %s\n", cfg.HomeDir())
			fmt.Printf("Config:     %s\n", cfg.ConfigPath())
			fmt.Println()
			fmt.Println("Sources:")

			for _, source := range sources.Describe(cfg.Sources, cfg.SourcePath) {
				fmt.Printf("  - name:   %s\n", source.Name)
				fmt.Printf("    type:   %s\n", source.Type)
				fmt.Printf("    file:   %s\n", source.File)
				fmt.Printf("    path:   %s\n", source.Path)
				fmt.Printf("    usable: %s\n", describeUsable(ctx, source.Type, downloader.SlotPrimary, source.Path))
				if source.Companion != nil {
					fmt.Printf("    companion file:   %s\n", source.Companion.File)
					fmt.Printf("    companion path:   %s\n", source.Companion.Path)
					fmt.Printf("    companion usable: %s\n", describeUsable(ctx, source.Type, downloader.SlotCompanion, source.Companion.Path))
				}
			}

			return nil
		},
	}
}

// describeUsable reports the same verdict the run uses, so `info` explains why a
// source was skipped instead of contradicting it. Missing and unopenable are
// distinguished because they call for different actions.
func describeUsable(ctx context.Context, sourceType string, slot downloader.Slot, path string) string {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "no (missing)"
		}
		return fmt.Sprintf("unknown (%v)", err)
	}
	if err := downloader.ValidateFileSlot(ctx, sourceType, slot, path, filepath.Base(path)); err != nil {
		return fmt.Sprintf("no (%v)", err)
	}
	return "yes"
}
