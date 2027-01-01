package main

import "github.com/spf13/cobra"

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "splitline",
		Short:         "Reverse proxy that shadows live traffic and diffs the responses",
		SilenceUsage:  true,
		SilenceErrors: true, // main prints the error once
	}
	root.AddCommand(newUpCmd(), newValidateCmd(), newDiffCmd(), newReplayCmd(), newCACmd(), newVersionCmd())
	return root
}
