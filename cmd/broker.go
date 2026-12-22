package cmd

import (
	"github.com/nats-io/nats.go"
	"github.com/spf13/cobra"
	"go.uber.org/fx"

	"github.com/formancehq/go-libs/v5/pkg/fx/messagingfx"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	"github.com/formancehq/go-libs/v5/pkg/service"
)

// brokerModule provides the publisher the flags select.
func brokerModule(cmd *cobra.Command) fx.Option {
	return fx.Options(
		messagingfx.PublishModuleFromFlags(cmd, service.IsDebug(cmd)),
		fx.Decorate(func(cb publish.NATSCallbacks) publish.NATSCallbacks { return natsCallbacks{cb} }),
	)
}

// natsCallbacks keeps an error of the NATS connection from stopping the
// process. The client reports one, such as a refused publish or an expired
// credential, with no subscription, and go-libs v5.14.0 logs the subject of
// that nil subscription (pkg/messaging/publish/nats.go:98): it panics in a
// goroutine of the client, where nothing recovers. Remove this type once
// go-libs checks it.
type natsCallbacks struct{ publish.NATSCallbacks }

func (c natsCallbacks) AsyncErrorCB(conn *nats.Conn, sub *nats.Subscription, err error) {
	if sub == nil {
		sub = &nats.Subscription{}
	}
	c.NATSCallbacks.AsyncErrorCB(conn, sub, err)
}
