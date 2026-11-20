package workflow

import (
	"context"
	"errors"
	"fmt"

	"git.sr.ht/~mr_mattr/codetyper/internal/task"
)

// MinStepBudgetUSD is the least a run must have left for an agent step to
// start; below it the run fails rather than burning the remainder on a turn
// that cannot finish.
const MinStepBudgetUSD = 0.05

// ErrBudgetExhausted is returned when a run has too little budget left.
var ErrBudgetExhausted = errors.New("workflow: run budget exhausted")

// Levers are the knobs the factory will later tune per step.
type Levers struct {
	Model     string  `json:"model"`
	Effort    string  `json:"effort"`
	BudgetUSD float64 `json:"budget_usd"`
	MaxTurns  int     `json:"max_turns"`
}

// LeverPolicy is the factory's defaults and maxima.
type LeverPolicy struct {
	Defaults Levers
	Caps     Levers
}

// Resolve applies the precedence factory defaults → workflow defaults → step
// → task, then the factory caps, then the run's remaining budget.
func (p *LeverPolicy) Resolve(_ context.Context, w *Defaults, s *Step, t *task.Task, remainingUSD float64) (Levers, error) {
	l := p.Defaults

	for _, layer := range []Levers{
		{Model: w.Model, Effort: w.Effort, BudgetUSD: w.BudgetUSD, MaxTurns: w.MaxTurns},
		{Model: s.Model, Effort: s.Effort, BudgetUSD: s.BudgetUSD, MaxTurns: s.MaxTurns},
		{Model: t.Levers.Model, Effort: t.Levers.Effort, MaxTurns: t.Limits.MaxTurns},
	} {
		l = l.overlay(layer)
	}

	if p.Caps.BudgetUSD > 0 {
		l.BudgetUSD = min(l.BudgetUSD, p.Caps.BudgetUSD)
	}

	if p.Caps.MaxTurns > 0 {
		l.MaxTurns = min(l.MaxTurns, p.Caps.MaxTurns)
	}

	if remainingUSD < MinStepBudgetUSD {
		return l, fmt.Errorf("%w: $%.2f left", ErrBudgetExhausted, remainingUSD)
	}

	l.BudgetUSD = min(l.BudgetUSD, remainingUSD)

	return l, nil
}

func (l Levers) overlay(o Levers) Levers {
	if o.Model != "" {
		l.Model = o.Model
	}

	if o.Effort != "" {
		l.Effort = o.Effort
	}

	if o.BudgetUSD > 0 {
		l.BudgetUSD = o.BudgetUSD
	}

	if o.MaxTurns > 0 {
		l.MaxTurns = o.MaxTurns
	}

	return l
}
