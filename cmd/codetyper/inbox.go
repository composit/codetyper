package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/relay"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// Answer command errors.
var (
	ErrNoAnswer      = errors.New("an answer is required")
	ErrBadDecision   = errors.New("a permission question is answered with: allow | deny [message]")
	ErrNotWaiting    = errors.New("run is not waiting or queued")
	ErrRunInProgress = errors.New("run is running in another process")
)

const (
	questionWidth = 72
	minAnswerArgs = 2
)

type inboxFlags struct {
	asJSON bool
}

func (a *app) newInboxCmd() *cobra.Command {
	f := &inboxFlags{}

	cmd := &cobra.Command{
		Use:   "inbox",
		Short: "List the questions waiting for you",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.showInbox(cmd, f)
		},
	}

	cmd.Flags().BoolVar(&f.asJSON, "json", false, "print JSON instead of a table")

	return cmd
}

func (a *app) showInbox(cmd *cobra.Command, f *inboxFlags) error {
	ctx := cmd.Context()

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	open, err := s.OpenQuestions(ctx, "")
	if err != nil {
		return fmt.Errorf("listing questions: %w", err)
	}

	if f.asJSON {
		return writeJSON(cmd.OutOrStdout(), open)
	}

	return writeInboxTable(cmd.OutOrStdout(), open)
}

func writeInboxTable(w io.Writer, qs []store.Question) error {
	tw := tabwriter.NewWriter(w, 0, 0, tablePadding, ' ', 0)

	fmt.Fprintln(tw, "ID\tRUN\tKIND\tAGE\tSTATE\tQUESTION")

	for i := range qs {
		q := &qs[i]
		state := "waiting"

		if q.Deferred() {
			state = "parked"
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(q.ID), shortID(q.RunID), q.Kind, time.Since(q.CreatedAt).Round(time.Minute), state,
			truncate(questionSummary(q), questionWidth))
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("writing table: %w", err)
	}

	return nil
}

// questionSummary renders a question's prompt for a table.
func questionSummary(q *store.Question) string {
	var p struct {
		Question string          `json:"question"`
		Options  []string        `json:"options"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}

	if err := json.Unmarshal(q.Prompt, &p); err != nil {
		return string(q.Prompt)
	}

	switch {
	case p.Question != "" && len(p.Options) > 0:
		return p.Question + " [" + strings.Join(p.Options, " | ") + "]"
	case p.Question != "":
		return p.Question
	case p.ToolName != "":
		return "allow " + p.ToolName + " " + string(p.Input) + "?"
	default:
		return string(q.Prompt)
	}
}

func (a *app) newAnswerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "answer <question> <answer...>",
		Short: "Answer a question; permission questions take allow or deny [message]",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < minAnswerArgs {
				return ErrNoAnswer
			}

			return a.answer(cmd, args[0], strings.Join(args[1:], " "))
		},
	}
}

func (a *app) answer(cmd *cobra.Command, idOrPrefix, text string) error {
	ctx := cmd.Context()

	s, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	defer closeStore(ctx, s)

	q, err := s.FindQuestion(ctx, idOrPrefix)
	if err != nil {
		return fmt.Errorf("finding question: %w", err)
	}

	payload, err := encodeAnswer(q.Kind, text)
	if err != nil {
		return err
	}

	if errAns := s.AnswerQuestion(ctx, q.ID, payload); errAns != nil {
		return fmt.Errorf("answering: %w", errAns)
	}

	r, err := s.GetRun(ctx, q.RunID)
	if err != nil {
		return fmt.Errorf("reading run: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "answered %s for run %s (%s)\n", shortID(q.ID), shortID(r.ID), r.Status)

	if r.Status == store.RunWaiting && q.Deferred() {
		fmt.Fprintf(cmd.OutOrStdout(), "the run is parked; the daemon resumes it, or run: codetyper resume %s\n", shortID(r.ID))
	}

	return nil
}

// encodeAnswer turns the operator's text into the stored answer shape.
func encodeAnswer(kind store.QuestionKind, text string) (json.RawMessage, error) {
	var v any

	switch kind {
	case store.QuestionAsk:
		v = map[string]string{"answer": text}
	case store.QuestionPermission:
		verb, message, _ := strings.Cut(text, " ")

		switch strings.ToLower(verb) {
		case relay.BehaviorAllow:
			v = relay.PermissionDecision{Behavior: relay.BehaviorAllow}
		case relay.BehaviorDeny:
			v = relay.PermissionDecision{Behavior: relay.BehaviorDeny, Message: strings.TrimSpace(message)}
		default:
			return nil, fmt.Errorf("%w: got %q", ErrBadDecision, text)
		}
	default:
		return nil, fmt.Errorf("%w: kind %q", ErrBadDecision, kind)
	}

	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding answer: %w", err)
	}

	return data, nil
}

type resumeFlags struct {
	execMode string
}

func (a *app) newResumeCmd() *cobra.Command {
	f := &resumeFlags{}

	cmd := &cobra.Command{
		Use:   "resume <run>",
		Short: "Continue a parked or queued run in this process",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.resume(cmd, args[0], f)
		},
	}

	cmd.Flags().StringVar(&f.execMode, "exec", execPodman, "where steps run, podman or host")

	return cmd
}

func (a *app) resume(cmd *cobra.Command, idOrPrefix string, f *resumeFlags) error {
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

	if a.client().Up(ctx) {
		return ErrDaemonUp
	}

	switch r.Status {
	case store.RunWaiting, store.RunQueued:
	case store.RunRunning:
		return fmt.Errorf("%w: %s", ErrRunInProgress, shortID(r.ID))
	case store.RunSucceeded, store.RunFailed, store.RunCanceled:
		return fmt.Errorf("%w: %s is %s", ErrNotWaiting, shortID(r.ID), r.Status)
	default:
		return fmt.Errorf("%w: %s is %s", ErrNotWaiting, shortID(r.ID), r.Status)
	}

	return a.executeNow(ctx, cmd.OutOrStdout(), s, r.ID, f.execMode)
}
