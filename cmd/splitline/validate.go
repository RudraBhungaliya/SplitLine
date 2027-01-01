package main

import (
	"fmt"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/spf13/cobra"
)

const defaultConfigPath = "splitline.yaml"

func newValidateCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check a configuration file and report every problem",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(path)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: valid (%d upstreams, %d routes, %d ignore rules)\n",
				path, len(cfg.Upstreams), len(cfg.Routes), len(cfg.Diff.Ignore))
			return err
		},
	}
	cmd.Flags().StringVarP(&path, "config", "c", defaultConfigPath, "configuration file")
	return cmd
}
