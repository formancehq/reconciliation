package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"

	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"

	"github.com/formancehq/reconciliation/internal/scheduler"
)

// The event relay runs on the replica that runs the scheduler, and only with
// a real broker: the other replicas would publish the same events again, and
// without a broker the cursor would pass events nobody read.
func TestRelayRunsOnTheSchedulerReplicaWithABroker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		run    bool
		reason string
	}{
		{"broker and scheduler", []string{"--" + publish.PublisherNatsEnabledFlag, "--scheduler-enabled"}, true, ""},
		{"broker, no scheduler", []string{"--" + publish.PublisherNatsEnabledFlag}, false, "does not run the scheduler"},
		{"scheduler, no broker", []string{"--scheduler-enabled"}, false, "no broker"},
		{"neither", nil, false, "no broker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			publish.AddFlags("reconciliation", cmd.Flags())
			scheduler.AddFlags(cmd.Flags())
			assert.NoError(t, cmd.Flags().Parse(tc.args))
			run, reason := relayMode(cmd)
			assert.Equal(t, tc.run, run)
			assert.Contains(t, reason, tc.reason)
		})
	}
}
