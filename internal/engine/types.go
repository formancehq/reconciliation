package engine

import (
	"math/big"
)

// Account is a ledger account as the templates read it. Fields are
// intentionally narrow: only what the templates need.
type Account struct {
	Address  string
	Ledger   string
	Metadata map[string]string
	Balance  *big.Int // single-asset shortcut: meaningful only when caller scoped to one asset
	Balances map[string]*big.Int
}
