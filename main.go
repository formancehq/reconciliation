package main

import (
	// The time zones of the rules' schedules, for an image with no zoneinfo
	// of its own: the host's database still comes first.
	_ "time/tzdata"

	"github.com/formancehq/reconciliation/cmd"
)

func main() {
	cmd.Execute()
}
