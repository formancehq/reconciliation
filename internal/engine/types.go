package engine

import (
	"math/big"
	"time"
)

// Account is a ledger account as the templates read it. Fields are
// intentionally narrow: only what the templates need.
type Account struct {
	Address      string
	Ledger       string
	Metadata     map[string]string
	Balance      *big.Int // single-asset shortcut: meaningful only when caller scoped to one asset
	Balances     map[string]*big.Int
	LastActivity time.Time
}

// Balance pairs an asset code with its amount. The amount uses *big.Int because
// the underlying ledger holds amounts as arbitrary-precision integers and we
// must not lose precision.
type Balance struct {
	Asset  string
	Amount *big.Int
}

// Posting is an individual ledger posting. Reserved for later templates
// (posting_rate, account_inactivity); no shipped template reads it.
type Posting struct {
	TxID        string
	Source      string
	Destination string
	Asset       string
	Amount      *big.Int
	At          time.Time
}
