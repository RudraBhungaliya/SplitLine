package main

import (
	"fmt"
	"path/filepath"

	"github.com/RudraBhungaliya/SplitLine/internal/tlsutil"
	"github.com/spf13/cobra"
)

func newCACmd() *cobra.Command {
	ca := &cobra.Command{Use: "ca", Short: "Manage the local certificate authority"}
	var dir string
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Generate a local root CA (ca.pem and ca.key)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cert, key := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca.key")
			if err := tlsutil.CreateCA(cert, key); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Created %s and %s.\n"+
				"Trust %[1]s on the clients that connect to SplitLine. Keep %[2]s private:\n"+
				"anyone who has it can impersonate any site to those clients.\n", cert, key)
			return err
		},
	}
	initCmd.Flags().StringVar(&dir, "dir", ".", "existing directory to write to")
	ca.AddCommand(initCmd)
	return ca
}
