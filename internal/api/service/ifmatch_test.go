package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

// Only a bare * or no header skips the version check (RFC 9110, section
// 13.1.1). A quoted "*" and an empty tag are entity tags no version has.
func TestIfMatch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		tag  string
		set  bool
		want controlstate.Version
	}{
		{want: controlstate.Absent},
		{tag: "*", set: true, want: controlstate.Absent},
		{tag: " * ", set: true, want: controlstate.Absent},
		{tag: `"3"`, set: true, want: 3},
		{tag: `W/"3"`, set: true, want: 3},
		{tag: `3`, set: true, want: 3},
		{tag: `""`, set: true, want: neverMatches},
		{tag: `W/""`, set: true, want: neverMatches},
		{tag: `"*"`, set: true, want: neverMatches},
		{tag: `W/"*"`, set: true, want: neverMatches},
		{tag: `"0"`, set: true, want: neverMatches},
		{tag: `"abc"`, set: true, want: neverMatches},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if tc.set {
				ctx = WithIfMatch(ctx, tc.tag)
			}
			require.Equal(t, tc.want, ifMatch(ctx))
		})
	}
}
