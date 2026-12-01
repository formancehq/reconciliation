//go:build it

package service

import "os"

// evalItAddr is the Ledger the integration tests run against.
func evalItAddr() string {
	if a := os.Getenv("RECON_LEDGER_ADDR"); a != "" {
		return a
	}
	return "127.0.0.1:8888"
}
