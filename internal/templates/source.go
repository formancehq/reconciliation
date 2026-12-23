package templates

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledgerschema"
)

// SourceKind says how a source produces its amount; empty means SourceLedger.
type SourceKind string

const (
	// SourceLedger reads the aggregate balance of a set of accounts.
	SourceLedger SourceKind = "ledger"
	// SourceAccountMetadata sums metadataKey, a base-10 integer in the minor
	// units of the declared asset, over the matched accounts: a balance that an
	// external connector writes as metadata, not as postings. The key is opaque
	// and need not contain the asset code.
	SourceAccountMetadata SourceKind = "account_metadata"
)

// AssetWildcard is the asset of a source that reads every asset its accounts
// hold: the rule gives one outcome per asset, aligned by exact asset code. The
// sources of a rule all declare the same asset, so a spec is wholly wildcard or
// wholly fixed (ADR-004).
const AssetWildcard = "*"

const maxSources = 32

var sourceIDPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

// Source is where a rule reads a balance: a named set of accounts of one
// ledger, and one asset, or AssetWildcard.
type Source struct {
	ID          string          `json:"id"`
	Label       string          `json:"label,omitempty"`
	Kind        SourceKind      `json:"kind,omitempty"`
	Ledger      string          `json:"ledger"`
	Query       json.RawMessage `json:"query"`
	MetadataKey string          `json:"metadataKey,omitempty"`
	Asset       string          `json:"asset"`

	// Holdings is set by a template that reads the source account by account
	// (engine.LedgerResolver.ListHoldings), so the create-time guard probes
	// that read. It is not part of a spec.
	Holdings bool `json:"-"`
}

func (s Source) wildcard() bool { return s.Asset == AssetWildcard }

func (s Source) kind() SourceKind {
	if s.Kind == "" {
		return SourceLedger
	}
	return s.Kind
}

func (s Source) displayLabel() string {
	if s.Label != "" {
		return s.Label
	}
	return s.ID
}

// validate names the source by its label, and the field by its path in the
// spec, such as sources[0].asset.
func (s Source) validate(path string) error {
	refuse := func(field, format string, args ...any) error {
		return fmt.Errorf("%w: Source %q %s (field: %s.%s)", ErrInvalidSpec, s.displayLabel(), fmt.Sprintf(format, args...), path, field)
	}
	switch {
	case !sourceIDPattern.MatchString(s.ID):
		return refuse("id", "has an invalid ID")
	case s.kind() != SourceLedger && s.kind() != SourceAccountMetadata:
		return refuse("kind", "kind %q must be one of %q, %q", s.Kind, SourceLedger, SourceAccountMetadata)
	case s.Asset == "":
		return refuse("asset", "is missing an asset")
	case s.wildcard() && s.kind() == SourceAccountMetadata:
		return refuse("asset", "cannot use asset %q for kind %q — a metadata source declares the one asset its key represents", AssetWildcard, SourceAccountMetadata)
	case !s.wildcard() && !engine.ValidAssetCode(s.Asset):
		return refuse("asset", "asset %q is not a valid asset code", s.Asset)
	case s.kind() == SourceLedger && s.MetadataKey != "":
		return refuse("metadataKey", "must not set metadataKey for kind %q", SourceLedger)
	case s.kind() == SourceAccountMetadata && s.MetadataKey == "":
		return refuse("metadataKey", "is missing metadataKey for kind %q", SourceAccountMetadata)
	case s.Ledger == "":
		return refuse("ledger", "is missing a ledger")
	case ledgerschema.IsEmptyQuery(s.Query):
		// A query with no predicate ({}, null) would read the whole ledger, whose
		// balances sum to zero: it counts as missing.
		return refuse("query", "is missing a query")
	}
	return nil
}

// validateSources checks a list of sources and gives the index of each ID.
func validateSources(sources []Source) (map[string]int, error) {
	if len(sources) < 2 {
		return nil, fmt.Errorf("%w: sources must contain at least two entries", ErrInvalidSpec)
	}
	if len(sources) > maxSources {
		return nil, fmt.Errorf("%w: sources must contain at most %d entries", ErrInvalidSpec, maxSources)
	}
	byID := make(map[string]int, len(sources))
	for i, source := range sources {
		if err := source.validate(fmt.Sprintf("sources[%d]", i)); err != nil {
			return nil, err
		}
		if previous, exists := byID[source.ID]; exists {
			return nil, fmt.Errorf("%w: Source ID %q is duplicated (fields: sources[%d].id, sources[%d].id)", ErrInvalidSpec, source.ID, previous, i)
		}
		byID[source.ID] = i
	}
	return byID, nil
}

// requireSameAsset refuses sources that declare different assets, a named asset
// next to the wildcard included.
func requireSameAsset(sources []Source) error {
	for i, s := range sources {
		if s.Asset != sources[0].Asset {
			return fmt.Errorf("%w: the sources must declare the same asset (field: sources[%d].asset)", ErrInvalidSpec, i)
		}
	}
	return nil
}

// read returns the source's balance by asset, without the assets it does not
// hold, and how many accounts it read one by one, limit at most.
func (s Source) read(ctx context.Context, ledger engine.LedgerResolver, limit int) (balances map[string]*big.Int, accountsRead int, err error) {
	if s.kind() == SourceAccountMetadata {
		var accounts []engine.Account
		accounts, err = ledger.ListAccounts(ctx, s.Ledger, s.Query, limit)
		if accountsRead = len(accounts); err == nil && accountsRead > 0 {
			var total *big.Int
			total, err = engine.SumAccountMetadataInt(accounts, s.MetadataKey)
			balances = map[string]*big.Int{s.Asset: total}
		}
	} else {
		balances, err = ledger.AggregateBalance(ctx, s.Ledger, s.Query)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("resolve Source %q: %w", s.displayLabel(), err)
	}
	return balances, accountsRead, nil
}

// readSources reads each source once, by source ID, within one accounts budget.
func readSources(ctx context.Context, sources []Source, ledger engine.LedgerResolver) (map[string]map[string]*big.Int, error) {
	out := make(map[string]map[string]*big.Int, len(sources))
	budget := engine.MaxAccountsScanned
	for _, s := range sources {
		balances, accountsRead, err := s.read(ctx, ledger, budget)
		if err != nil {
			return nil, err
		}
		budget -= accountsRead
		out[s.ID] = balances
	}
	return out, nil
}

// reading is what a source reports for one asset: Source names that asset,
// never the wildcard. An asset the source does not hold reads as zero, with
// Present false: the template decides what absence means.
type reading struct {
	Source  Source
	Balance *big.Int
	Present bool
}

func (s Source) at(asset string, balances map[string]*big.Int) reading {
	balance, present := balances[asset]
	s.Asset = asset
	return reading{Source: s, Balance: new(big.Int).Set(zeroIfNil(balance)), Present: present}
}

func (r reading) evidence() map[string]any {
	out := map[string]any{
		"id":      r.Source.ID,
		"kind":    string(r.Source.kind()),
		"asset":   r.Source.Asset,
		"balance": r.Balance.String(),
		"present": r.Present,
	}
	if r.Source.Label != "" {
		out["label"] = r.Source.Label
	}
	return out
}

// evaluatePerAsset reads the sources once and gives one outcome per asset: the
// asset the sources declare, or, with the wildcard, each asset one of them
// holds.
func evaluatePerAsset(
	ctx context.Context,
	sources []Source,
	ledger engine.LedgerResolver,
	outcome func(asset string, readings map[string]reading) Outcome,
) ([]Outcome, error) {
	if len(sources) == 0 {
		return nil, fmt.Errorf("%w: sources are required", ErrInvalidSpec)
	}
	balances, err := readSources(ctx, sources, ledger)
	if err != nil {
		return nil, err
	}
	assets := []string{sources[0].Asset}
	if sources[0].wildcard() {
		assets = unionAssets(slices.Collect(maps.Values(balances))...)
	}
	outcomes := make([]Outcome, 0, len(assets))
	for _, asset := range assets {
		readings := make(map[string]reading, len(sources))
		for _, s := range sources {
			readings[s.ID] = s.at(asset, balances[s.ID])
		}
		outcomes = append(outcomes, outcome(asset, readings))
	}
	return outcomes, nil
}

// Term is one source of a signed sum, with its weight.
type Term struct {
	Source      string `json:"source"`
	Coefficient int64  `json:"coefficient"`
}

// validateTerms checks that the sums of a spec, by field name, take every
// source exactly once in all.
func validateTerms(byID map[string]int, sums map[string][]Term) error {
	seen := make(map[string]string, len(byID))
	for _, field := range sortedKeys(sums) {
		if len(sums[field]) == 0 {
			return fmt.Errorf("%w: %s must contain at least one entry", ErrInvalidSpec, field)
		}
		for i, term := range sums[field] {
			path := fmt.Sprintf("%s[%d]", field, i)
			if _, ok := byID[term.Source]; !ok {
				return fmt.Errorf("%w: unknown Source %q (field: %s.source)", ErrInvalidSpec, term.Source, path)
			}
			if previous, ok := seen[term.Source]; ok {
				return fmt.Errorf("%w: Source %q is used more than once (fields: %s, %s.source)", ErrInvalidSpec, term.Source, previous, path)
			}
			if term.Coefficient == 0 || term.Coefficient == math.MinInt64 {
				return fmt.Errorf("%w: coefficient must be a non-zero integer (field: %s.coefficient)", ErrInvalidSpec, path)
			}
			seen[term.Source] = path + ".source"
		}
	}
	for _, id := range sortedKeys(byID) {
		if _, ok := seen[id]; !ok {
			return fmt.Errorf("%w: Source %q is used in no term (field: sources[%d].id)", ErrInvalidSpec, id, byID[id])
		}
	}
	return nil
}

// sumTerms is the signed sum of the terms, with the evidence of each one.
func sumTerms(terms []Term, readings map[string]reading) (*big.Int, []map[string]any) {
	total := new(big.Int)
	evidence := make([]map[string]any, 0, len(terms))
	for _, term := range terms {
		r := readings[term.Source]
		contribution := new(big.Int).Mul(r.Balance, big.NewInt(term.Coefficient))
		total.Add(total, contribution)
		e := r.evidence()
		e["coefficient"] = term.Coefficient
		e["contribution"] = contribution.String()
		evidence = append(evidence, e)
	}
	return total, evidence
}
