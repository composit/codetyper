// Package daemon is the long-running side of the factory: a scheduler that
// claims queued runs, resumes parked ones when their answers arrive, picks
// up runs a previous process left mid-way, expires stale questions and
// notifies the operator when a run ends.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/inbox"
	"git.sr.ht/~mr_mattr/codetyper/internal/logging"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/task"
	"git.sr.ht/~mr_mattr/codetyper/internal/workflow"
)

const (
	defaultPoll    = 5 * time.Second
	defaultMaxRuns = 2
	summaryWidth   = 400
	shortIDLen     = 8
)

// Scheduler drives runs to completion with bounded concurrency.
type Scheduler struct {
	Store    *store.Store
	Runner   *workflow.Runner
	Notifier inbox.Notifier
	active   map[string]struct{}
	wake     chan struct{}
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// InboxURL goes into notifications.
	InboxURL string
	// capNotified avoids repeating the daily-cap notification.
	capNotified string
	// DefaultBudgetUSD and CapBudgetUSD resolve a submitted task's budget.
	DefaultBudgetUSD float64
	CapBudgetUSD     float64
	// Poll is the scan interval; MaxRuns the concurrency.
	Poll    time.Duration
	MaxRuns int
	mu      sync.Mutex
	wg      sync.WaitGroup
	// recovered is set after the first tick picked up running runs.
	recovered bool
}

// Submit records a task as a queued run and wakes the scheduler.
func (sc *Scheduler) Submit(ctx context.Context, t *task.Task) (*store.Run, error) {
	id := store.NewID()
	t.ApplyDefaults(ctx, id)

	budget := t.Limits.BudgetUSD
	if budget == 0 {
		budget = sc.DefaultBudgetUSD
	}

	if sc.CapBudgetUSD > 0 {
		budget = min(budget, sc.CapBudgetUSD)
	}

	r := &store.Run{
		ID: id, Status: store.RunQueued, Workflow: t.Workflow, Repo: t.Repo, Base: t.Base, Branch: t.Branch,
		Task: *t, BudgetUSD: budget, CreatedAt: sc.now(),
	}

	if err := sc.Store.CreateRun(ctx, r); err != nil {
		return nil, fmt.Errorf("recording run: %w", err)
	}

	slog.InfoContext(ctx, "run queued", "run", r.ID, "workflow", r.Workflow, "repo", r.Repo, "branch", r.Branch)
	sc.Wake()

	return r, nil
}

// Wake makes the scheduler scan for work now rather than at the next poll.
func (sc *Scheduler) Wake() {
	sc.init()

	select {
	case sc.wake <- struct{}{}:
	default:
	}
}

// Run scans for work until ctx ends, then waits for active runs to stop
// (they are interrupted through ctx and resume on the next start).
func (sc *Scheduler) Run(ctx context.Context) error {
	sc.init()

	poll := sc.Poll
	if poll <= 0 {
		poll = defaultPoll
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		sc.Tick(ctx)

		select {
		case <-ctx.Done():
			sc.wg.Wait()

			return fmt.Errorf("scheduler stopped: %w", ctx.Err())
		case <-ticker.C:
		case <-sc.wake:
		}
	}
}

// Tick does one scan: expire, then start whatever has work and fits.
func (sc *Scheduler) Tick(ctx context.Context) {
	sc.init()

	if failed, err := workflow.Expire(ctx, sc.Store, sc.now()); err != nil {
		slog.WarnContext(ctx, "expiring questions", "error", err)
	} else {
		for _, id := range failed {
			sc.notifyTerminal(ctx, id)
		}
	}

	for _, id := range sc.claimable(ctx) {
		sc.start(ctx, id)
	}
}

// claimable lists run ids that should be running and are not.
func (sc *Scheduler) claimable(ctx context.Context) []string {
	statuses := []store.RunStatus{store.RunQueued, store.RunWaiting}

	sc.mu.Lock()
	if !sc.recovered {
		statuses = append(statuses, store.RunRunning)
		sc.recovered = true
	}

	free := sc.maxRuns() - len(sc.active)
	sc.mu.Unlock()

	var ids []string

	for _, status := range statuses {
		runs, err := sc.Store.ListRuns(ctx, store.RunFilter{Status: status})
		if err != nil {
			slog.WarnContext(ctx, "listing runs", "status", status, "error", err)

			continue
		}

		// Oldest first.
		for _, r := range slices.Backward(runs) { //nolint:gocritic // a handful of rows per tick; indexing trips nilaway on the nil slice
			if len(ids) >= free {
				break
			}

			if sc.isActive(r.ID) {
				continue
			}

			if status == store.RunWaiting && !sc.resumable(ctx, r.ID) {
				continue
			}

			ids = append(ids, r.ID)
		}
	}

	return ids
}

// resumable reports whether a parked run's pending questions are answered.
func (sc *Scheduler) resumable(ctx context.Context, runID string) bool {
	last, err := sc.Store.LastStep(ctx, runID)
	if err != nil {
		return false
	}

	pending, err := sc.Store.PendingDeliveries(ctx, last.ID)
	if err != nil || len(pending) == 0 {
		return false
	}

	for i := range pending {
		if !pending[i].Answered() {
			return false
		}
	}

	return true
}

func (sc *Scheduler) start(ctx context.Context, runID string) {
	sc.mu.Lock()

	if _, ok := sc.active[runID]; ok {
		sc.mu.Unlock()

		return
	}

	sc.active[runID] = struct{}{}
	sc.mu.Unlock()

	sc.wg.Go(func() {
		defer func() {
			sc.mu.Lock()
			delete(sc.active, runID)
			sc.mu.Unlock()
			sc.Wake()
		}()

		rctx := logging.WithRunID(ctx, runID)
		err := sc.Runner.Run(rctx, runID)

		switch {
		case err == nil, errors.Is(err, workflow.ErrStepFailed), errors.Is(err, workflow.ErrBudgetExhausted):
			sc.notifyTerminal(rctx, runID)
		case errors.Is(err, workflow.ErrDailyCap):
			sc.notifyDailyCap(rctx, err)
		case ctx.Err() != nil:
			slog.InfoContext(rctx, "run interrupted by shutdown", "run", runID)
		default:
			slog.ErrorContext(rctx, "run ended with a factory error", "run", runID, "error", err)
			sc.notifyTerminal(rctx, runID)
		}
	})
}

// notifyTerminal tells the operator how a run ended.
func (sc *Scheduler) notifyTerminal(ctx context.Context, runID string) {
	if sc.Notifier == nil {
		return
	}

	run, err := sc.Store.GetRun(ctx, runID)
	if err != nil || !run.Status.Terminal() {
		return
	}

	outcome, err := workflow.Summarize(ctx, sc.Store, runID)
	if err != nil {
		slog.WarnContext(ctx, "summarizing run", "error", err)

		outcome = &workflow.Outcome{}
	}

	n := &inbox.Notification{
		Title:    fmt.Sprintf("codetyper: %s %s", run.Task.Title, run.Status),
		Body:     terminalBody(run, outcome),
		ClickURL: sc.InboxURL,
		Tags:     []string{"run", string(run.Status)},
	}

	if err := sc.Notifier.Notify(ctx, n); err != nil {
		slog.WarnContext(ctx, "notifying run outcome", "run", runID, "error", err)
	}
}

func terminalBody(run *store.Run, outcome *workflow.Outcome) string {
	var b strings.Builder

	fmt.Fprintf(&b, "$%.2f on %s (%s)", run.CostUSD, run.Branch, run.ID[:shortIDLen])

	if run.Error != "" {
		b.WriteString("\n" + truncate(run.Error, summaryWidth))
	}

	if outcome.Summary != "" {
		b.WriteString("\n" + truncate(outcome.Summary, summaryWidth))
	}

	for _, q := range outcome.OpenQuestions {
		b.WriteString("\n? " + q)
	}

	return b.String()
}

// notifyDailyCap notifies once per day that spending stopped.
func (sc *Scheduler) notifyDailyCap(ctx context.Context, cause error) {
	today := sc.now().Format(time.DateOnly)

	sc.mu.Lock()
	already := sc.capNotified == today
	sc.capNotified = today
	sc.mu.Unlock()

	if already || sc.Notifier == nil {
		return
	}

	n := &inbox.Notification{Title: "codetyper: daily cap reached", Body: cause.Error(), ClickURL: sc.InboxURL, Tags: []string{"cap"}}
	if err := sc.Notifier.Notify(ctx, n); err != nil {
		slog.WarnContext(ctx, "notifying daily cap", "error", err)
	}
}

func (sc *Scheduler) init() {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	if sc.active == nil {
		sc.active = make(map[string]struct{})
	}

	if sc.wake == nil {
		sc.wake = make(chan struct{}, 1)
	}
}

func (sc *Scheduler) isActive(id string) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	_, ok := sc.active[id]

	return ok
}

func (sc *Scheduler) maxRuns() int {
	if sc.MaxRuns <= 0 {
		return defaultMaxRuns
	}

	return sc.MaxRuns
}

func (sc *Scheduler) now() time.Time {
	if sc.Now != nil {
		return sc.Now()
	}

	return time.Now()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n-1] + "…"
}
