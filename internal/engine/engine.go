// Package engine holds what every template evaluation shares: the reads of the
// monitored ledgers and the accounts budget. ADR-006 removed the CEL kernel:
// templates are typed Go, and nothing parses, stores or evaluates an
// expression.
package engine

// MaxAccountsScanned caps how many accounts one evaluation reads account by
// account (account_metadata, which sums one metadata value per account, and
// account_differences), so a source that matches too much fails the evaluation
// instead of filling the memory.
const MaxAccountsScanned = 50_000
