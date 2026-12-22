package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	schema "github.com/formancehq/reconciliation/internal/ledgerschema"
)

// ListHoldings returns the accounts matching query that hold asset now, in
// address order, each with what was credited to it and debited from it. The
// Ledger selects them through `has asset`, which the query dialect of a rule
// does not offer: the read adds it. A default Ledger read is linearizable, and
// waits for the indexes it uses, so it sees every booking that returned before
// it started.
//
// It aborts with an error, and never truncates, past limit accounts.
func (r *Reader) ListHoldings(ctx context.Context, ledgerName string, query json.RawMessage, asset string, limit int) (engine.Holdings, error) {
	filter, err := holdingsFilter(query, asset)
	if err != nil {
		return engine.Holdings{}, fmt.Errorf("translate query for %s: %w", ledgerName, err)
	}

	out := engine.Holdings{Accounts: make([]engine.Holding, 0, 256)}
	if err := r.client.QueryAccountsFunc(ctx, ledgerName, filter, func(acct *commonpb.Account) error {
		if len(out.Accounts) >= limit {
			return fmt.Errorf("listHoldings: matched more than %d accounts holding %s on %q (accounts budget)", limit, asset, ledgerName)
		}
		holding, err := holdingOf(acct, asset)
		if err != nil {
			return fmt.Errorf("listHoldings on %q: account %d of the list: %w", ledgerName, len(out.Accounts)+1, err)
		}
		out.Accounts = append(out.Accounts, holding)

		return nil
	}); err != nil {
		return engine.Holdings{}, err
	}

	return out, nil
}

func holdingsFilter(query json.RawMessage, asset string) (*commonpb.QueryFilter, error) {
	filter, err := schema.TranslateQuery(query, dataLedgerLeaf)
	if err != nil {
		return nil, err
	}
	hasAsset, err := schema.FilterAccountHasAsset(asset)
	if err != nil {
		return nil, err
	}

	return schema.FilterAll(filter, hasAsset), nil
}

// holdingOf reads an account's volumes in asset. The account matched `has
// asset`, so it has a cell: an answer without one, or with a volume that does
// not read, is an error and never a zero. The error does not name the account:
// it ends up in an alert, which carries no address.
func holdingOf(acct *commonpb.Account, asset string) (engine.Holding, error) {
	h := engine.Holding{
		Address: acct.GetAddress(), Input: new(big.Int), Output: new(big.Int),
		Metadata: commonpb.MetadataToMap(acct.GetMetadata()),
	}
	if h.Address == "" {
		return engine.Holding{}, errors.New("it has no address")
	}
	cells := 0
	for _, v := range acct.GetVolumes() {
		if v.GetAsset() != asset {
			continue
		}
		if v.GetVolumes() == nil {
			return engine.Holding{}, fmt.Errorf("a cell of %s has no volumes", asset)
		}
		in, err := v.GetVolumes().GetInput().ToBigInt()
		if err != nil {
			return engine.Holding{}, fmt.Errorf("input of %s: %w", asset, err)
		}
		out, err := v.GetVolumes().GetOutput().ToBigInt()
		if err != nil {
			return engine.Holding{}, fmt.Errorf("output of %s: %w", asset, err)
		}
		h.Input.Add(h.Input, in)
		h.Output.Add(h.Output, out)
		cells++
	}
	if cells == 0 {
		return engine.Holding{}, fmt.Errorf("it matched has asset %s and came back without a volume of it", asset)
	}

	return h, nil
}
