package relay_test

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case.

type addInput struct {
	A int `json:"a"`
	B int `json:"b"`
}

// connectOverRelays runs an MCP server with one tool, "add", and connects a client to
// it. Each side has its own pool, like in separate programs.
func connectOverRelays(t *testing.T, relays []*relay.FakeRelay) *mcp.ClientSession {
	t.Helper()
	serverPool, clientPool := relay.NewFakePool(t, relays...), relay.NewFakePool(t, relays...)
	var urls []string
	for _, r := range relays {
		urls = append(urls, r.URL())
	}
	serverSigner, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	clientSigner, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	serverKey, err := serverSigner.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "add"}, func(_ context.Context, _ *mcp.CallToolRequest, in addInput) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint(in.A + in.B)}}}, nil, nil
	})
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:     serverSigner,
		Pool:       serverPool,
		Relays:     urls,
		MCPServer:  mcpServer,
		Encryption: core.EncryptionDisabled,
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- server.Run(t.Context()) }()
	t.Cleanup(func() {
		if err := <-ended; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	synctest.Wait() // until Run has subscribed

	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       clientSigner,
		Pool:         clientPool,
		Relays:       urls,
		ServerPubKey: serverKey,
		Encryption:   core.EncryptionDisabled,
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewClientTransport: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// mustAdd fails unless the tool adds a and b within limit. It returns when no message
// is on its way.
func mustAdd(t *testing.T, session *mcp.ClientSession, a, b int, limit time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "add", Arguments: addInput{a, b}})
	if err != nil {
		t.Fatalf("add %d and %d: %v", a, b, err)
	}
	if text, ok := result.Content[0].(*mcp.TextContent); !ok || text.Text != fmt.Sprint(a+b) {
		t.Errorf("add %d and %d returned %+v", a, b, result.Content[0])
	}
	// Wait for the copies from the other relay. The Nostr library has a data race when a
	// connection closes at the moment that an event arrives.
	synctest.Wait()
}

// src/transport/nostr-transport-reconnection.test.ts: "should handle relay restart and continue processing
// requests", "should handle multiple relay restarts", "should handle relay being offline for extended
// period (10 seconds)" and "should handle one relay dropping in multi-relay setup"
func TestConformanceReconnection_RelayOutage(t *testing.T) {
	tests := []struct {
		name    string
		relays  int
		outages []time.Duration // of the first relay, one after the other
	}{
		{name: "one restart", relays: 1, outages: []time.Duration{0}},
		{name: "two restarts", relays: 1, outages: []time.Duration{0, 0}},
		{name: "offline for 10 seconds", relays: 1, outages: []time.Duration{10 * time.Second}},
		{name: "one of two relays", relays: 2, outages: []time.Duration{10 * time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var relays []*relay.FakeRelay
				for range tt.relays {
					relays = append(relays, &relay.FakeRelay{})
				}
				session := connectOverRelays(t, relays)
				mustAdd(t, session, 5, 3, time.Second)

				for i, outage := range tt.outages {
					relays[0].SetDown(true)
					if tt.relays > 1 { // the other relay is enough
						mustAdd(t, session, 10, 20, time.Second)
						if tools, err := session.ListTools(t.Context(), nil); err != nil || len(tools.Tools) != 1 {
							t.Errorf("ListTools = %+v, %v, want one tool", tools, err)
						}
					}
					time.Sleep(outage)
					relays[0].SetDown(false)
					mustAdd(t, session, 15, i, 15*time.Second)
				}
				time.Sleep(time.Minute) // until every side uses every relay again
				mustAdd(t, session, 15, 25, time.Second)
			})
		})
	}
}
