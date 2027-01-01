package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/RudraBhungaliya/SplitLine/internal/diff"
	"github.com/spf13/cobra"
)

// errRegression makes the process exit with 1 without printing an error: the
// command worked, and its report has already said what differs.
var errRegression = errors.New("responses differ")

func newDiffCmd() *cobra.Command {
	var primaryPath, shadowPath, rulesPath, format string
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Compare two JSON response bodies",
		Long: "Compare two JSON response bodies.\n\n" +
			"Exits with 0 if they match, 1 if they differ and 2 if the comparison failed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "text" && format != "json" {
				return fmt.Errorf("--format %q must be text or json", format)
			}
			comparer := new(diff.Comparer)
			if rulesPath != "" {
				var err error
				if comparer, err = diff.LoadRules(rulesPath); err != nil {
					return err
				}
			}
			primary, err := os.ReadFile(primaryPath)
			if err != nil {
				return err
			}
			shadow, err := os.ReadFile(shadowPath)
			if err != nil {
				return err
			}
			result := comparer.Compare(diff.Response{Body: primary}, diff.Response{Body: shadow})
			out := cmd.OutOrStdout()
			if format == "json" {
				err = diff.WriteJSON(out, result)
			} else {
				err = diff.WriteHuman(out, result, useColor(out))
			}
			if err == nil && !result.Match {
				err = errRegression
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&primaryPath, "primary", "a", "", "primary response file")
	cmd.Flags().StringVarP(&shadowPath, "shadow", "b", "", "shadow response file")
	cmd.Flags().StringVar(&rulesPath, "rules", "", "YAML file with expected differences")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text or json")
	cmd.MarkFlagRequired("primary")
	cmd.MarkFlagRequired("shadow")
	return cmd
}

// useColor reports whether w is a terminal and NO_COLOR is unset.
func useColor(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
