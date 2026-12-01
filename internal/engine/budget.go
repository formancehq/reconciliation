package engine

import "time"

// Limits bound one evaluation.
type Limits struct {
	// MaxAccountsScanned caps how many accounts a single evaluation can fetch
	// when a template lists a set account by account.
	MaxAccountsScanned int

	// MaxWallClock is the intended bound of one evaluation. Templates read
	// through the caller's context, so the caller applies it.
	MaxWallClock time.Duration
}

// DefaultLimits are the limits of an Engine built without overrides.
var DefaultLimits = Limits{
	MaxAccountsScanned: 50_000,
	MaxWallClock:       30 * time.Second,
}

// mergeLimits fills every zero field of override from defaults, so a caller
// that sets one limit does not silently disable the others.
func mergeLimits(override, defaults Limits) Limits {
	if override.MaxAccountsScanned == 0 {
		override.MaxAccountsScanned = defaults.MaxAccountsScanned
	}
	if override.MaxWallClock == 0 {
		override.MaxWallClock = defaults.MaxWallClock
	}
	return override
}
