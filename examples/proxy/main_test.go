package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

type greetInput struct {
	Name string `json:"name"`
}

func TestRunProxyOverRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		serverKeys := signer.Generate()
		serverKey, err := signer.New(ctx, serverKeys.SecretHex, nil)
		if err != nil {
			t.Fatalf("signer.New: %v", err)
		}
		mcpServer := mcp.NewServer(&mcp.Implementation{Name: "remote", Version: "1.0.0"}, nil)
		mcp.AddTool(mcpServer, &mcp.Tool{Name: "greet", Description: "Greets someone"},
			func(_ context.Context, _ *mcp.CallToolRequest, in greetInput) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hi " + in.Name}}}, nil, nil
			})
		server, err := transport.NewServer(transport.ServerOptions{
			Signer:    serverKey,
			Pool:      pool,
			Relays:    []string{"ws://test"},
			MCPServer: mcpServer,
			Logger:    slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		serverDone := make(chan error, 1)
		go func() { serverDone <- server.Run(ctx) }()
		synctest.Wait()

		clientSide, proxySide := mcp.NewInMemoryTransports()
		cfg := config{
			relay:  "ws://test",
			key:    signer.Generate().SecretHex,
			server: serverKeys.Npub,
		}
		proxyDone := make(chan error, 1)
		go func() { proxyDone <- runProxy(ctx, cfg, pool, proxySide) }()

		client := mcp.NewClient(&mcp.Implementation{Name: "local-client", Version: "1.0.0"}, nil)
		session, err := client.Connect(ctx, clientSide, nil)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "greet", Arguments: map[string]any{"name": "Ada"}})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if got := result.Content[0].(*mcp.TextContent).Text; got != "hi Ada" {
			t.Errorf("greet = %q, want %q", got, "hi Ada")
		}
		_ = session.Close()

		cancel()
		if err := <-proxyDone; err != nil {
			t.Errorf("proxy: %v", err)
		}
		if err := <-serverDone; err != nil {
			t.Errorf("server: %v", err)
		}
	})
}

func TestRunProxyChecksConfig(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*config)
		wantErr string
	}{
		{"no server", func(c *config) { c.server = "" }, "no server"},
		{"no key", func(c *config) { c.key = "" }, "no secret key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{
				relay:  "ws://test",
				key:    signer.Generate().SecretHex,
				server: signer.Generate().Npub,
			}
			tt.change(&cfg)
			local, _ := mcp.NewInMemoryTransports()
			err := runProxy(t.Context(), cfg, memrelay.New(), local)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one that mentions %q", err, tt.wantErr)
			}
		})
	}
}
