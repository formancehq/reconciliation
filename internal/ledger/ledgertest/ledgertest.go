// Package ledgertest holds the Ledger calls only tests make: creating and
// deleting scratch ledgers, seeding account metadata, committing a batch
// under a key, reading one account, walking every transaction of a ledger,
// and setting the cluster's signing policy.
//
// The service never deletes a ledger, and its runtime token keeps the
// provisioning scopes (ledger:WriteLedger among them), so these calls stay out
// of the production client. Production code must not import this package.
package ledgertest

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// Client is the part of *ledger.Client the helpers drive. It is an interface,
// not the concrete type, so that the ledger package's own tests can use the
// helpers without an import cycle.
type Client interface {
	Apply(ctx context.Context, requests ...*servicepb.Request) (*servicepb.ApplyResponse, error)
	ApplyIdempotentReplay(ctx context.Context, key string, requests ...*servicepb.Request) (*servicepb.ApplyResponse, bool, error)
	CreateLedgerWithMetadata(ctx context.Context, name string, schema []*commonpb.SetMetadataFieldTypeCommand, accountTypes map[string]*commonpb.AccountType, enforcement commonpb.ChartEnforcementMode, metadata map[string]*commonpb.MetadataValue) error
	ListTransactionsPage(ctx context.Context, ledgerName string, filter *commonpb.QueryFilter, cursor string, size int) ([]*commonpb.Transaction, string, error)
	Service() servicepb.BucketServiceClient
}

// CreateLedger creates a ledger with an initial metadata schema, account types
// and chart-enforcement mode; an existing ledger is left as it is. The zero
// value of ChartEnforcementMode is STRICT: pass AUDIT explicitly for a
// ledger without a chart.
func CreateLedger(ctx context.Context, c Client, name string, schema []*commonpb.SetMetadataFieldTypeCommand, accountTypes map[string]*commonpb.AccountType, enforcement commonpb.ChartEnforcementMode) error {
	return c.CreateLedgerWithMetadata(ctx, name, schema, accountTypes, enforcement, nil)
}

// DeleteLedger removes a ledger, as a test's cleanup. A ledger that does not
// exist is not an error, so cleanup can run twice.
func DeleteLedger(ctx context.Context, c Client, name string) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_DeleteLedger{
			DeleteLedger: &servicepb.DeleteLedgerRequest{Name: name},
		},
	})
	if status.Code(err) == codes.NotFound {
		return nil
	}

	return err
}

// AddMetadataRequest sets typed metadata on an account, without a
// transaction. Setting metadata on a fresh address creates the account.
func AddMetadataRequest(ledgerName, address string, metadata map[string]*commonpb.MetadataValue) *servicepb.Request {
	return &servicepb.Request{
		Type: &servicepb.Request_Apply{
			Apply: &servicepb.LedgerApplyRequest{
				Ledger: ledgerName,
				Action: &servicepb.LedgerAction{
					Data: &servicepb.LedgerAction_AddMetadata{
						AddMetadata: &commonpb.SaveMetadataCommand{
							Target: &commonpb.Target{
								Target: &commonpb.Target_Account{
									Account: &commonpb.TargetAccount{Addr: address},
								},
							},
							Metadata: metadata,
						},
					},
				},
			},
		},
	}
}

// SaveAccountMetadataValues commits AddMetadataRequest.
func SaveAccountMetadataValues(ctx context.Context, c Client, ledgerName, address string, metadata map[string]*commonpb.MetadataValue) error {
	_, err := c.Apply(ctx, AddMetadataRequest(ledgerName, address, metadata))

	return err
}

// ApplyIdempotent commits requests as one atomic batch under an idempotency
// key: the Ledger replays the first outcome for the same key and content, and
// refuses the same key with another content (AlreadyExists).
func ApplyIdempotent(ctx context.Context, c Client, key string, requests ...*servicepb.Request) (*servicepb.ApplyResponse, error) {
	resp, _, err := c.ApplyIdempotentReplay(ctx, key, requests...)

	return resp, err
}

// GetAccount reads one account (volumes and metadata) by address, from live
// state, with its colors collapsed: one volume per asset, as the service's
// own reads see them.
func GetAccount(ctx context.Context, c Client, ledgerName, address string) (*commonpb.Account, error) {
	acct, err := c.Service().GetAccount(ctx, &servicepb.GetAccountRequest{
		Ledger:         ledgerName,
		Address:        address,
		CollapseColors: true,
	})
	if err != nil {
		return nil, fmt.Errorf("get account %s@%s: %w", address, ledgerName, err)
	}

	return acct, nil
}

// ListTransactionsFunc calls fn on every transaction matching filter, newest
// first, page by page. It stops at the first error fn returns.
func ListTransactionsFunc(ctx context.Context, c Client, ledgerName string, filter *commonpb.QueryFilter, fn func(*commonpb.Transaction) error) error {
	var cursor string
	for {
		txs, next, err := c.ListTransactionsPage(ctx, ledgerName, filter, cursor, 0)
		if err != nil {
			return err
		}
		for _, tx := range txs {
			if err := fn(tx); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

// SetSigningConfig turns the cluster's require_signatures policy on or off.
// The policy is cluster-wide, so only a test on a Ledger of its own may call
// it. Once the cluster knows a signing key the request must be signed: pass a
// client that signs with a registered key.
func SetSigningConfig(ctx context.Context, c Client, requireSignatures bool) error {
	_, err := c.Apply(ctx, &servicepb.Request{
		Type: &servicepb.Request_SetSigningConfig{
			SetSigningConfig: &servicepb.SetSigningConfigRequest{RequireSignatures: requireSignatures},
		},
	})

	return err
}
