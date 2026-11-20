package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/version"
)

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the build version",
		Args:  cobra.NoArgs,
		// No config or logging needed; skip the root's setup.
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error { return nil },
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			if err != nil {
				return fmt.Errorf("writing version: %w", err)
			}

			return nil
		},
	}
}
