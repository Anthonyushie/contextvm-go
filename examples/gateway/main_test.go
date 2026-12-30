package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

type echoInput struct {
	Message string `json:"message"`
}

// TestMain lets the test binary stand in for a stdio MCP server when invoked with -test-stdio.
func TestMain(m *testing.M) {
	if slices.Contains(os.Args[1:], "-test-stdio") {
		server := mcp.NewServer(&mcp.Implementation{Name: "test-stdio", Version: "1.0.0"}, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Returns the message"},
			func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Message}}}, nil, nil
			})
		if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func TestServeOverRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := signer.Generate()
		cfg := config{
			relay:   "ws://test",
			key:     keys.Nsec,
			command: []string{os.Args[0], "-test-stdio"},
		}
		pool := memrelay.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- serve(ctx, cfg, pool, outW) }()

		lines := bufio.NewScanner(outR)
		for _, want := range []string{"npub: " + keys.Npub, "hex:  " + keys.PubKeyHex} {
			if !lines.Scan() || lines.Text() != want {
				t.Errorf("printed %q, want %q", lines.Text(), want)
			}
		}
		synctest.Wait()

		clientKey, err := signer.New(ctx, signer.Generate().SecretHex, nil)
		if err != nil {
			t.Fatalf("signer.New: %v", err)
		}
		serverKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
		if err != nil {
			t.Fatalf("PubKeyFromHex: %v", err)
		}
		clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
			Signer:       clientKey,
			Pool:         pool,
			Relays:       []string{cfg.relay},
			ServerPubKey: serverKey,
			Logger:       slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("NewClientTransport: %v", err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
		session, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "hi"}})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if got := result.Content[0].(*mcp.TextContent).Text; got != "hi" {
			t.Errorf("echo = %q, want %q", got, "hi")
		}
		_ = session.Close()

		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
}

func TestServeChecksConfig(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*config)
		wantErr string
	}{
		{"no relay", func(c *config) { c.relay = "" }, "no relay"},
		{"no key", func(c *config) { c.key = "" }, "no secret key"},
		{"no command", func(c *config) { c.command = nil }, "no command"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{
				relay:   "ws://test",
				key:     signer.Generate().SecretHex,
				command: []string{os.Args[0], "-test-stdio"},
			}
			tt.change(&cfg)
			err := serve(t.Context(), cfg, memrelay.New(), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one that mentions %q", err, tt.wantErr)
			}
		})
	}
}
