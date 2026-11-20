package main

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

const (
	defaultRunsLimit = 50
	shortIDLen       = 8
	titleWidth       = 48
	tablePadding     = 2
)

type runsFlags struct {
	status   string
	workflow string
	repo     string
	limit    int
	asJSON   bool
}

func (a *app) newRunsCmd() *cobra.Command {
	f := &runsFlags{}

	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List runs, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.listRuns(cmd, f)
		},
	}

	cmd.Flags().StringVarP(&f.status, "status", "s", "", "only runs with this status")
	cmd.Flags().StringVarP(&f.workflow, "workflow", "w", "", "only runs of this workflow")
	cmd.Flags().StringVarP(&f.repo, "repo", "r", "", "only runs against this repo")
	cmd.Flags().IntVarP(&f.limit, "limit", "n", defaultRunsLimit, "maximum rows (0 for all)")
	cmd.Flags().BoolVar(&f.asJSON, "json", false, "print JSON instead of a table")

	return cmd
}

func (a *app) listRuns(cmd *cobra.Command, f *runsFlags) error {
	ctx := cmd.Context()

	filter := store.RunFilter{Workflow: f.workflow, Repo: f.repo, Limit: f.limit}

	if f.status != "" {
		st, err := store.ParseRunStatus(ctx, f.status)
		if err != nil {
			return fmt.Errorf("parsing --status: %w", err)
		}

		filter.Status = st
	}

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	runs, err := s.ListRuns(ctx, filter)
	if err != nil {
		return fmt.Errorf("listing runs: %w", err)
	}

	if f.asJSON {
		return writeJSON(cmd.OutOrStdout(), runs)
	}

	return writeRunsTable(cmd.OutOrStdout(), runs)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encoding json: %w", err)
	}

	return nil
}

func writeRunsTable(w io.Writer, runs []store.Run) error {
	tw := tabwriter.NewWriter(w, 0, 0, tablePadding, ' ', 0)

	fmt.Fprintln(tw, "ID\tSTATUS\tWORKFLOW\tREPO\tBRANCH\tCOST\tCREATED\tTITLE")

	for i := range runs {
		r := &runs[i]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t$%.2f\t%s\t%s\n",
			shortID(r.ID), r.Status, r.Workflow, r.Repo, r.Branch, r.CostUSD,
			r.CreatedAt.Local().Format(time.DateTime), truncate(r.Task.Title, titleWidth)) //nolint:gosmopolitan // operator-facing table shows local time
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("writing table: %w", err)
	}

	return nil
}

func shortID(id string) string {
	if len(id) <= shortIDLen {
		return id
	}

	return id[:shortIDLen]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n-1] + "…"
}
