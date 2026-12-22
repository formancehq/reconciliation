package cmd

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/formancehq/go-libs/v5/pkg/cloud/aws/iam"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	logging "github.com/formancehq/go-libs/v5/pkg/observe/log"
	"github.com/formancehq/go-libs/v5/pkg/service"
)

// A NATS server that refuses a publish reports it on the connection, with no
// subscription. The process logs it and goes on: the API and the scheduled
// controls do not depend on the broker.
func TestARefusedNATSPublishDoesNotStopTheProcess(t *testing.T) {
	logs := &syncBuffer{}
	var pub message.Publisher
	app := brokerApp(t, logs, &pub, "--"+publish.PublisherNatsEnabledFlag,
		"--"+publish.PublisherNatsURLFlag+"=nats://"+natsThatRefusesPublishes(t), "--"+publish.PublisherNatsAutoProvisionFlag+"=false")
	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() { _ = app.Stop(t.Context()) })

	// The publish itself waits for an acknowledgement that never comes.
	go func() { _ = pub.Publish("reconciliation", message.NewMessage("1", []byte("{}"))) }()
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), "Permissions Violation") }, 5*time.Second, 5*time.Millisecond)
}

// The callbacks exist with NATS alone: without it the module still starts.
func TestTheBrokerModuleStartsWithoutNATS(t *testing.T) {
	var pub message.Publisher
	require.NoError(t, brokerApp(t, io.Discard, &pub).Start(t.Context()))
}

func brokerApp(t *testing.T, logs io.Writer, pub *message.Publisher, args ...string) *fx.App {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	publish.AddFlags(ServiceName, cmd.Flags())
	iam.AddFlags(cmd.Flags())
	service.AddFlags(cmd.Flags())
	require.NoError(t, cmd.Flags().Parse(args))
	return fx.New(fx.NopLogger,
		fx.Provide(func() logging.Logger { return logging.NewDefaultLogger(logs, false, false, false) }),
		brokerModule(cmd),
		fx.Populate(pub),
	)
}

// natsThatRefusesPublishes speaks as much of the NATS protocol as a publish
// needs, and answers each one with a permissions violation.
func natsThatRefusesPublishes(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.WriteString(conn, `INFO {"server_id":"x","version":"2.12.0","max_payload":1048576,"headers":true,"proto":1}`+"\r\n")
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					switch verb, rest, _ := strings.Cut(lines.Text(), " "); verb {
					case "PING":
						_, _ = io.WriteString(conn, "PONG\r\n")
					case "PUB", "HPUB":
						subject, _, _ := strings.Cut(rest, " ")
						_, _ = io.WriteString(conn, `-ERR 'Permissions Violation for Publish to "`+subject+`"'`+"\r\n")
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// syncBuffer collects logs written from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
