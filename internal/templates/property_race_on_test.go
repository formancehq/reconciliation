//go:build race

package templates

// propRaceEnabled scales the property runs down under the race detector, which
// slows big.Int arithmetic about tenfold and adds nothing to a single-goroutine
// computation; the full run is the plain `go test`.
const propRaceEnabled = true
