package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// ErrNoRunID is returned when logs is called without a run.
var ErrNoRunID = errors.New("a run id (or unique prefix) is required")

const (
	logsPageSize = 500
	followPause  = time.Second
	previewWidth = 160
)

type logsFlags struct {
	raw    bool
	follow bool
}

func (a *app) newLogsCmd() *cobra.Command {
	f := &logsFlags{}

	cmd := &cobra.Command{
		Use:   "logs <run>",
		Short: "Show a run's recorded events",
		Long: `Prints what the factory recorded for a run: step state changes, command
output, relay questions and decisions, and a one-line digest of each agent
protocol message. --raw prints every protocol line in full.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.showLogs(cmd, args[0], f)
		},
	}

	cmd.Flags().BoolVar(&f.raw, "raw", false, "print full protocol lines")
	cmd.Flags().BoolVarP(&f.follow, "follow", "f", false, "keep printing new events until the run finishes")

	return cmd
}

func (a *app) showLogs(cmd *cobra.Command, idOrPrefix string, f *logsFlags) error {
	ctx := cmd.Context()

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	r, err := s.FindRun(ctx, idOrPrefix)
	if err != nil {
		return fmt.Errorf("finding run: %w", err)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "run %s  %s  %s  %s  $%.3f\n", shortID(r.ID), r.Status, r.Workflow, r.Branch, r.CostUSD)

	after, err := printEvents(ctx, out, s, r.ID, 0, f.raw)
	if err != nil {
		return err
	}

	if !f.follow {
		return nil
	}

	return a.followRun(ctx, out, s, r.ID, after, f.raw)
}

// printEvents prints the events after the given id and returns the last id printed.
func printEvents(ctx context.Context, out io.Writer, s *store.Store, runID string, after int64, raw bool) (int64, error) {
	for {
		events, err := s.ListEvents(ctx, runID, after, logsPageSize)
		if err != nil {
			return after, fmt.Errorf("listing events: %w", err)
		}

		for i := range events {
			printEvent(out, &events[i], raw)
			after = events[i].ID
		}

		if len(events) < logsPageSize {
			return after, nil
		}
	}
}

// followRun keeps printing new events until the run stops running.
func (a *app) followRun(ctx context.Context, out io.Writer, s *store.Store, runID string, after int64, raw bool) error {
	for {
		current, err := s.GetRun(ctx, runID)
		if err != nil {
			return fmt.Errorf("checking run: %w", err)
		}

		if after, err = printEvents(ctx, out, s, runID, after, raw); err != nil {
			return err
		}

		if current.Status.Terminal() || current.Status == store.RunWaiting {
			fmt.Fprintf(out, "run %s  %s  $%.3f\n", shortID(runID), current.Status, current.CostUSD)

			return nil
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(followPause):
		}
	}
}

func printEvent(w io.Writer, ev *store.Event, raw bool) {
	ts := ev.TS.Local().Format(time.TimeOnly) //nolint:gosmopolitan // operator-facing output

	if ev.Kind != "stream" || raw {
		fmt.Fprintf(w, "%s %-16s %s\n", ts, ev.Kind, ev.Payload)

		return
	}

	if digest := digestStream(ev.Payload); digest != "" {
		fmt.Fprintf(w, "%s %-16s %s\n", ts, "agent", digest)
	}
}

// streamMsg is the subset of a protocol line the digest needs.
type streamMsg struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Result  string `json:"result"`
	Message struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	TotalCost float64 `json:"total_cost_usd"`
	NumTurns  int     `json:"num_turns"`
	IsError   bool    `json:"is_error"`
}

// digestStream renders one protocol line as a short human line.
func digestStream(payload string) string {
	var m streamMsg
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return truncate(payload, previewWidth)
	}

	switch m.Type {
	case "system":
		return "system " + m.Subtype
	case "assistant":
		parts := make([]string, 0, len(m.Message.Content))

		for _, c := range m.Message.Content {
			switch c.Type {
			case "text":
				parts = append(parts, truncate(strings.ReplaceAll(c.Text, "\n", " "), previewWidth))
			case "tool_use":
				parts = append(parts, c.Name+" "+truncate(string(c.Input), previewWidth))
			}
		}

		return strings.Join(parts, " | ")
	case "result":
		return fmt.Sprintf("result %s error=%v turns=%d cost=$%.4f %s", m.Subtype, m.IsError, m.NumTurns, m.TotalCost, truncate(strings.ReplaceAll(m.Result, "\n", " "), previewWidth))
	default:
		return ""
	}
}
