package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// Recovery counts what Recover finished.
type Recovery struct {
	// DeletedRules is the number of deleted rules whose alert sweep was cut
	// short; AlertsClosed the alerts it resolved for them.
	DeletedRules, AlertsClosed int
	// Failed counts the rules whose sweep failed. Recover goes on with the
	// next rule and returns their errors joined.
	Failed int
}

// Recover finishes, at startup, the rule deletions a crash or a restart cut
// short: a deleted rule that still counts open or acknowledged alerts
// has an unfinished sweep. The scheduler lists no deleted rule, so nothing else
// finishes one but a second DELETE. Expired acceptances are the scheduler's.
//
// Deleted rules are read one page at a time, and each page's counts in one
// read.
func (s *PortService) Recover(ctx context.Context) (Recovery, error) {
	var out Recovery
	var failures []error
	at := stamp(s.now())
	deleted := controlstate.Match{rulelife.FieldState: {rulelife.StateDeleted}}
	err := rulelife.Sweep(ctx, s.cs, rulelife.KindRule, deleted, func(page []controlstate.Entry) error {
		keys := make([]controlstate.Key, 0, len(page))
		for _, e := range page {
			keys = append(keys, controlstate.CountsOf(e.Key))
		}
		counts, err := s.cs.Load(ctx, keys...)
		if err != nil {
			return err
		}
		for _, e := range page {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c := counts.Get(controlstate.CountsOf(e.Key)).Balances; c[rulelife.AssetOpen]+c[rulelife.AssetAck] == 0 {
				continue
			}
			n, err := rulelife.CloseAlerts(ctx, s.cs, e.Key.ID, at, s.attempts)
			if err != nil {
				// One rule that keeps failing must not leave the others
				// unswept: record it and go on.
				out.Failed++
				failures = append(failures, fmt.Errorf("finish the deletion of rule %s: %w", e.Key.ID, err))
				continue
			}
			if n > 0 {
				out.DeletedRules++
				out.AlertsClosed += n
			}
		}
		return nil
	})
	return out, errors.Join(append(failures, err)...)
}
