//go:build interop

package interop

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const (
	relayAddress = "localhost:3334"
	relayURL     = "ws://" + relayAddress

	readyTimeout  = 30 * time.Second
	clientTimeout = time.Minute // for one run of ts/client.mjs
)

// requireRelay fails the test when the local relay is not running.
func requireRelay(t *testing.T) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relayAddress, 5*time.Second)
	if err != nil {
		t.Fatalf("no relay is running (start it with `go run .` in ../contextvm-relay): %v", err)
	}
	conn.Close()
}

// startTSServer starts ts/server.mjs with a new key and returns its public key once
// it can receive requests. The server stops when the test ends. Each env entry has
// the form "CVM_ENCRYPTION=required" and overrides the defaults.
func startTSServer(t *testing.T, env ...string) nostr.PubKey {
	t.Helper()
	requireRelay(t)
	keys := signer.Generate()

	cmd := exec.CommandContext(t.Context(), "node", "ts/server.mjs")
	cmd.Env = append(os.Environ(),
		"CVM_SERVER_SK="+keys.SecretHex,
		"CVM_RELAY="+relayURL,
		"CVM_ENCRYPTION=disabled",
		"CVM_GIFTWRAP=optional",
	)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stderr = t.Output()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("starting the TypeScript server: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("starting the TypeScript server: %v", err)
	}
	cmd.Cancel = stdin.Close // the server stops when its stdin closes
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the TypeScript server: %v", err)
	}

	ready := make(chan string, 1)
	exited := make(chan struct{})
	var exitErr error // read it only after exited is closed
	go func() {
		defer close(exited)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if pubKey, ok := strings.CutPrefix(lines.Text(), "READY "); ok {
				ready <- pubKey
			}
		}
		exitErr = cmd.Wait()
	}()
	t.Cleanup(func() { <-exited }) // t.Context has ended by now, which stops the server

	select {
	case pubKey := <-ready:
		if pubKey != keys.PubKeyHex {
			t.Fatalf("the TypeScript server has public key %s, want %s", pubKey, keys.PubKeyHex)
		}
	case <-exited:
		t.Fatalf("the TypeScript server stopped; it needs Node 22 or newer and `npm ci` in interop/ts: %v", exitErr)
	case <-time.After(readyTimeout):
		t.Fatalf("the TypeScript server was not ready within %v", readyTimeout)
	}
	pubKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
	if err != nil {
		t.Fatalf("decoding the server's public key: %v", err)
	}
	return pubKey
}

// connectGoClient connects an MCP client with a new key to server through our
// ClientTransport. The session closes when the test ends.
func connectGoClient(t *testing.T, server nostr.PubKey) *mcp.ClientSession {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	pool := relay.NewNostrPool()
	t.Cleanup(func() { pool.Close() })
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       []string{relayURL},
		ServerPubKey: server,
		Encryption:   core.EncryptionDisabled,
	})
	if err != nil {
		t.Fatalf("NewClientTransport: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "go-interop-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// callTool calls a tool and returns its result, which must be one text.
func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("%s returned %d contents, want 1", name, len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s returned %T, want text", name, result.Content[0])
	}
	if result.IsError {
		t.Fatalf("%s reported an error: %s", name, text.Text)
	}
	return text.Text
}

// livePool closes live once the server's subscription is live. The relay never
// stores requests, so one that is sent too early would be lost.
type livePool struct {
	relay.Pool
	live chan struct{}
}

func (p livePool) Subscribe(ctx context.Context, urls []string, filter nostr.Filter) (<-chan nostr.Event, error) {
	events, err := p.Pool.Subscribe(ctx, urls, filter)
	if err == nil {
		close(p.live)
	}
	return events, err
}

// startGoServer runs our server with a new key in this process until the test
// ends. It has the tools that ts/client.mjs calls: echo and add. It returns its
// public key, once it can receive requests, and a channel that gets the name of
// the client for every call of echo.
func startGoServer(t *testing.T) (nostr.PubKey, <-chan string) {
	t.Helper()
	requireRelay(t)
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	pubKey, err := key.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}

	type echoInput struct {
		Message string `json:"message"`
	}
	type addInput struct {
		A float64 `json:"a"`
		B float64 `json:"b"`
	}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	callers := make(chan string, 10)
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "go-interop-server", Version: "1.0.0"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "echo"}, func(_ context.Context, req *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
		callers <- req.ClientInfo().Name
		return text(in.Message), nil, nil
	})
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "add"}, func(_ context.Context, _ *mcp.CallToolRequest, in addInput) (*mcp.CallToolResult, any, error) {
		return text(strconv.FormatFloat(in.A+in.B, 'f', -1, 64)), nil, nil
	})

	nostrPool := relay.NewNostrPool()
	t.Cleanup(func() { nostrPool.Close() }) // runs after the cleanup below
	pool := livePool{Pool: nostrPool, live: make(chan struct{})}
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:     key,
		Pool:       pool,
		Relays:     []string{relayURL},
		MCPServer:  mcpServer,
		Info:       transport.ServerInfo{Name: "go-interop-server"},
		Encryption: core.EncryptionDisabled,
		Logger:     slog.New(slog.NewTextHandler(t.Output(), nil)),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ended := make(chan struct{})
	var runErr error // read it only after ended is closed
	go func() {
		defer close(ended)
		runErr = server.Run(t.Context())
	}()
	t.Cleanup(func() { // t.Context has ended by now, which stops the server
		<-ended
		if runErr != nil {
			t.Errorf("Run: %v", runErr)
		}
	})

	select {
	case <-pool.live:
	case <-ended:
		t.Fatalf("the server stopped: %v", runErr)
	case <-time.After(readyTimeout):
		t.Fatalf("the server was not ready within %v", readyTimeout)
	}
	return pubKey, callers
}

// tsClientResult is what ts/client.mjs prints.
type tsClientResult struct {
	Tools []string `json:"tools"`
	Echo  string   `json:"echo"`
	Add   string   `json:"add"`
}

// runTSClient runs ts/client.mjs with a new key against server. Each env entry has
// the form "CVM_STATELESS=1" and overrides the defaults.
func runTSClient(t *testing.T, server nostr.PubKey, env ...string) tsClientResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), clientTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "ts/client.mjs", server.Hex())
	cmd.Env = append(os.Environ(),
		"CVM_CLIENT_SK="+signer.Generate().SecretHex,
		"CVM_RELAY="+relayURL,
		"CVM_ENCRYPTION=disabled",
		"CVM_GIFTWRAP=optional",
		"CVM_STATELESS=0",
	)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stderr = t.Output()
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("the TypeScript client failed; it needs Node 22 or newer and `npm ci` in interop/ts: %v", err)
	}
	var result tsClientResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("the TypeScript client printed %q: %v", output, err)
	}
	return result
}
