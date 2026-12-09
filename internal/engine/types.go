package engine

// Account is a ledger account as the templates read it. Fields are
// intentionally narrow: only what the templates need. It carries no balance:
// every source's balance is read by AggregateBalance, so the templates share
// one definition of it.
type Account struct {
	Address  string
	Ledger   string
	Metadata map[string]string
}
