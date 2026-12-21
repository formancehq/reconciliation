package engine

import "math/big"

// Account is a ledger account as the templates read it. Fields are
// intentionally narrow: only what the templates need. It carries no balance:
// a source's balance is read by AggregateBalance, and the balance of each
// account by ListHoldings.
type Account struct {
	Address  string
	Ledger   string
	Metadata map[string]string
}

// Holding is what one account holds in one asset, summed across colors.
type Holding struct {
	Address string
	// Input is the total credited and Output the total debited since the
	// account last held nothing: an EPHEMERAL account that reaches zero starts
	// again from zero.
	Input, Output *big.Int
	Metadata      map[string]string
}

// Balance is the signed balance of the holding.
func (h Holding) Balance() *big.Int { return new(big.Int).Sub(h.Input, h.Output) }

// Holdings is the answer of LedgerResolver.ListHoldings.
type Holdings struct {
	Accounts []Holding
}
