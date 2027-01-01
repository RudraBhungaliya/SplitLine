package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// The commands below fix the command-line interface. Each fails with a clear
// error until the phase in CLAUDE.md that implements it.

func notImplemented(phase int) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		return fmt.Errorf("%s is not implemented yet (planned for phase %d)", cmd.CommandPath(), phase)
	}
}

func newUpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start the proxy (not implemented yet)",
		Args:  cobra.NoArgs,
		RunE:  notImplemented(2),
	}
	cmd.Flags().StringP("config", "c", defaultConfigPath, "configuration file")
	return cmd
}

func newCACmd() *cobra.Command {
	ca := &cobra.Command{Use: "ca", Short: "Manage the local certificate authority"}
	ca.AddCommand(&cobra.Command{
		Use:   "init",
		Short: "Generate a local root CA (not implemented yet)",
		Args:  cobra.NoArgs,
		RunE:  notImplemented(2),
	})
	return ca
}

func newDiffCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Compare two JSON responses (not implemented yet)",
		Args:  cobra.NoArgs,
		RunE:  notImplemented(5),
	}
	cmd.Flags().StringP("primary", "a", "", "primary response file")
	cmd.Flags().StringP("shadow", "b", "", "shadow response file")
	cmd.Flags().String("rules", "", "ignore rules file")
	return cmd
}

func newReplayCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "replay",
		Short: "Replay a recorded cassette (not implemented yet)",
		Args:  cobra.NoArgs,
		RunE:  notImplemented(6),
	}
	cmd.Flags().StringP("file", "f", "", "cassette file")
	cmd.Flags().String("target", "", "base URL to send requests to")
	cmd.Flags().String("rate", "1x", "replay speed, such as 1x or 10x")
	return cmd
}
