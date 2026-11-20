package workflow

import (
	"context"
	"encoding/json"
	"fmt"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// Outcome is what a terminal notification says about a run.
type Outcome struct {
	Summary       string
	OpenQuestions []string
}

// Summarize pulls the latest agent step's summary and open_questions, if the
// workflow's schema produced them.
func Summarize(ctx context.Context, s *store.Store, runID string) (*Outcome, error) {
	steps, err := s.ListSteps(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("listing steps: %w", err)
	}

	out := &Outcome{}

	for i := range steps {
		st := &steps[i]
		if st.Kind != store.StepAgent || st.Status != store.StepSucceeded || len(st.OutputJSON) == 0 {
			continue
		}

		var fields struct {
			Summary       string   `json:"summary"`
			OpenQuestions []string `json:"open_questions"`
		}

		if json.Unmarshal(st.OutputJSON, &fields) != nil {
			continue
		}

		if fields.Summary != "" {
			out.Summary = fields.Summary
			out.OpenQuestions = fields.OpenQuestions
		}
	}

	return out, nil
}
