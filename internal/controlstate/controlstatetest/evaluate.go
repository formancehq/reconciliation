package controlstatetest

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// Summary is what an evaluation did: what its capture says, and the data
// alerts it wrote, counted from its commits since the capture lists the first
// transitions only.
type Summary struct {
	Verdict                                    string
	Opened, Occurred, Reopened, Resolved, Kept int // Kept: a failure written on an alert that stays accepted
	Unchanged, Transitions                     int
	Notable                                    bool
	CaptureSeq                                 uint64
	Period                                     string
	At                                         time.Time
	Failure                                    error
}

// Evaluate is alertlife.Evaluate with a summary of what it did.
func Evaluate(ctx context.Context, s alertlife.Store, run alertlife.Run, eval alertlife.Evaluator, maxAttempts int) (Summary, error) {
	c := &counting{Store: s}
	capture, err := alertlife.Evaluate(ctx, c, run, eval, maxAttempts)
	if err != nil {
		return c.sum, err
	}
	f := capture.Fields
	c.sum.Verdict, c.sum.CaptureSeq, c.sum.Period = f[alertlife.FieldVerdict], capture.Seq, f["period"]
	c.sum.Notable = f[rulelife.FieldNotable] == "true"
	c.sum.Unchanged, _ = strconv.Atoi(f["occurrencesUnchanged"])
	c.sum.Transitions, _ = strconv.Atoi(f["transitionCount"])
	if f[alertlife.FieldError] != "" {
		c.sum.Failure = errors.New(f[alertlife.FieldError])
	}
	c.sum.At, err = time.Parse(time.RFC3339Nano, f["at"])
	return c.sum, err
}

type counting struct {
	alertlife.Store
	sum Summary
}

func (c *counting) Commit(ctx context.Context, uow controlstate.UnitOfWork) (controlstate.Receipt, error) {
	r, err := c.Store.Commit(ctx, uow)
	if err != nil {
		return r, err
	}
	for _, w := range uow.Put {
		if w.Record == nil || w.Record.Kind != "activity" || w.Fields[alertlife.FieldPeriod] == alertlife.MetaPeriod {
			continue
		}
		switch f := w.Record.Fields; f["action"] {
		case "alert.opened":
			c.sum.Opened++
		case "alert.reopened":
			c.sum.Reopened++
		case "alert.resolved":
			c.sum.Resolved++
		case "alert.occurred":
			if f["fromStatus"] == alertlife.StatusAccepted {
				c.sum.Kept++
			} else {
				c.sum.Occurred++
			}
		}
	}
	return r, nil
}
