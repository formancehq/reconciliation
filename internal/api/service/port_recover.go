package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/controlstate/alertlife"
	"github.com/formancehq/reconciliation/internal/controlstate/rulelife"
)

// Recovery counts what Recover finished.
type Recovery struct {
	// DeletedRules is the number of deleted rules whose alert sweep was cut
	// short; AlertsClosed the alerts it resolved for them.
	DeletedRules, AlertsClosed int
	// AcceptancesReopened counts the expired acceptances reopened.
	AcceptancesReopened int
	// Failed counts the rules whose sweep failed. Recover goes on with the
	// next rule and returns their errors joined.
	Failed int
}

// Recover finishes the sweeps a crash or a restart cut short, at startup.
// The rules' gauges find them without listing alerts: a deleted rule whose
// gauge still counts open or acknowledged alerts has an unfinished deletion
// sweep, and a rule whose gauge counts accepted alerts may hold expired
// acceptances. Rules are read one page at a time, and each page's gauges in
// one read. An adapter without gauges runs both sweeps for every rule.
func (s *PortService) Recover(ctx context.Context) (Recovery, error) {
	var out Recovery
	var failures []error
	at := s.now()
	err := rulelife.Sweep(ctx, s.cs, rulelife.KindRule, nil, func(page []controlstate.Entry) error {
		counts, err := s.gauges(ctx, page)
		if err != nil {
			return err
		}
		for _, e := range page {
			if err := ctx.Err(); err != nil {
				return err
			}
			c, known := counts[e.Key]
			switch {
			case rulelife.Deleted(e):
				if known && c[alertlife.AssetOpen]+c[alertlife.AssetAck] == 0 {
					continue
				}
				n, err := rulelife.CloseAlerts(ctx, s.cs, e.Key.ID, stamp(at), s.attempts)
				if err != nil {
					// One rule that keeps failing must not leave the
					// others unswept: record it and go on.
					out.Failed++
					failures = append(failures, fmt.Errorf("finish the deletion of rule %s: %w", e.Key.ID, err))
					continue
				}
				if n > 0 {
					out.DeletedRules++
					out.AlertsClosed += n
				}
			default:
				if known && c[alertlife.AssetAccepted] == 0 {
					continue
				}
				n, err := alertlife.ExpireAcceptances(ctx, s.cs, e.Key.ID, at, s.attempts, episodeFields...)
				out.AcceptancesReopened += n
				if err != nil {
					out.Failed++
					failures = append(failures, fmt.Errorf("expire the acceptances of rule %s: %w", e.Key.ID, err))
				}
			}
		}
		return nil
	})
	return out, errors.Join(append(failures, err)...)
}

// gauges reads the gauges of a page of rules; nil without the capability,
// which makes every rule a candidate.
func (s *PortService) gauges(ctx context.Context, rules []controlstate.Entry) (map[controlstate.Key]map[string]int64, error) {
	g, ok := s.cs.(gaugeReader)
	if !ok {
		return nil, nil
	}
	keys := make([]controlstate.Key, 0, len(rules))
	for _, e := range rules {
		keys = append(keys, e.Key)
	}
	counts, err := g.Gauges(ctx, keys...)
	if err != nil {
		return nil, err
	}
	// A rule whose gauge was never posted to holds nothing.
	for _, k := range keys {
		if _, ok := counts[k]; !ok {
			counts[k] = map[string]int64{}
		}
	}
	return counts, nil
}
