//go:build interop

package interop

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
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

	// caseTimeout is for one case, with the start of its TypeScript process.
	caseTimeout = 30 * time.Second
)

// caseContext returns the context for one case. It ends after caseTimeout, or when the test
// ends, before its cleanups run.
func caseContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), caseTimeout)
	t.Cleanup(cancel)
	return ctx
}

// settings are the encryption settings of both sides in one test.
type settings struct {
	mode core.EncryptionMode
	wrap core.GiftWrapMode

	// The kinds we expect on the relay: of the client's first message, and of all others.
	first, others nostr.Kind
}

func plaintext() settings {
	return settings{mode: core.EncryptionDisabled, first: core.KindMessage, others: core.KindMessage}
}

func encrypted1059() settings {
	return settings{core.EncryptionRequired, core.GiftWrapPersistent, core.KindGiftWrap, core.KindGiftWrap}
}

func encrypted21059() settings {
	return settings{core.EncryptionRequired, core.GiftWrapEphemeral, core.KindEphemeralGiftWrap, core.KindEphemeralGiftWrap}
}

// defaults are the settings that both SDKs use when nobody sets any. The client does not know
// what the server supports until the first answer.
func defaults() settings {
	return settings{core.EncryptionOptional, core.GiftWrapOptional, core.KindGiftWrap, core.KindEphemeralGiftWrap}
}

// env returns the settings for the scripts in ts.
func (s settings) env() []string {
	return []string{"CVM_ENCRYPTION=" + s.mode.String(), "CVM_GIFTWRAP=" + s.wrap.String()}
}

// checkKinds compares the kinds of the events on the relay with what s expects.
func checkKinds(t *testing.T, s settings, fromClient, fromServer []nostr.Kind) {
	t.Helper()
	if len(fromClient) < 2 || len(fromServer) == 0 {
		t.Fatalf("the client sent %d events and the server %d, want more", len(fromClient), len(fromServer))
	}
	if fromClient[0] != s.first {
		t.Errorf("the client's first event has kind %d, want %d", fromClient[0], s.first)
	}
	for _, kind := range slices.Concat(fromClient[1:], fromServer) {
		if kind != s.others {
			t.Errorf("the client sent the kinds %d and the server %d, want only %d after the first", fromClient, fromServer, s.others)
			return
		}
	}
}

// recordingPool remembers the kind of every event that our side sends and receives.
type recordingPool struct {
	relay.Pool

	mu             sync.Mutex
	sent, received []nostr.Kind
}

func (p *recordingPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	p.mu.Lock()
	p.sent = append(p.sent, evt.Kind)
	p.mu.Unlock()
	return p.Pool.Publish(ctx, urls, evt)
}

func (p *recordingPool) Subscribe(ctx context.Context, urls []string, filter nostr.Filter) (<-chan nostr.Event, error) {
	events, err := p.Pool.Subscribe(ctx, urls, filter)
	if err != nil {
		return nil, err
	}
	out := make(chan nostr.Event)
	go func() { // ends with the subscription
		defer close(out)
		for evt := range events {
			p.mu.Lock()
			p.received = append(p.received, evt.Kind)
			p.mu.Unlock()
			select {
			case out <- evt:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (p *recordingPool) kinds() (sent, received []nostr.Kind) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent), slices.Clone(p.received)
}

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
// it can receive requests. The server stops when the test ends.
func startTSServer(ctx context.Context, t *testing.T, s settings) nostr.PubKey {
	t.Helper()
	requireRelay(t)
	keys := signer.Generate()

	cmd := exec.CommandContext(ctx, "node", "ts/server.mjs")
	cmd.Env = append(os.Environ(),
		"CVM_SERVER_SK="+keys.SecretHex,
		"CVM_RELAY="+relayURL,
	)
	cmd.Env = append(cmd.Env, s.env()...)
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
	t.Cleanup(func() { <-exited }) // ctx has ended by now, which stops the server

	select {
	case pubKey := <-ready:
		if pubKey != keys.PubKeyHex {
			t.Fatalf("the TypeScript server has public key %s, want %s", pubKey, keys.PubKeyHex)
		}
	case <-ctx.Done():
		t.Fatalf("the TypeScript server was not ready in time: %v", ctx.Err())
	case <-exited:
		t.Fatalf("the TypeScript server stopped; it needs Node 22 or newer and `npm ci` in interop/ts: %v", exitErr)
	}
	pubKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
	if err != nil {
		t.Fatalf("decoding the server's public key: %v", err)
	}
	return pubKey
}

// connectGoClient connects an MCP client with a new key to server through our
// ClientTransport, which it returns too. The session closes when the test ends. The
// pool shows what the client sent and received.
func connectGoClient(ctx context.Context, t *testing.T, server nostr.PubKey, s settings, stateless bool) (*mcp.ClientSession, *transport.ClientTransport, *recordingPool) {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	pool := &recordingPool{Pool: relay.NewNostrPool()}
	t.Cleanup(func() { pool.Close() })
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       []string{relayURL},
		ServerPubKey: server,
		Encryption:   s.mode,
		GiftWrap:     s.wrap,
		Stateless:    stateless,
	})
	if err != nil {
		t.Fatalf("NewClientTransport: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "go-interop-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session, clientTransport, pool
}

// callTool calls a tool and returns its result, which must be one text.
func callTool(ctx context.Context, t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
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

// goServer is our server, as startGoServer started it.
type goServer struct {
	key     nostr.Keyer
	pubKey  nostr.PubKey
	callers <-chan string  // gets the name of the client for every call of echo
	wire    *recordingPool // shows what the server sent and received
}

// startGoServer runs our server with a new key on the relay at url. It runs in this
// process until the test ends, and has the tools that ts/client.mjs calls: echo and
// add. startGoServer returns once the server can receive requests.
func startGoServer(ctx context.Context, t *testing.T, s settings, url string) goServer {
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

	recorder := &recordingPool{Pool: relay.NewNostrPool()}
	t.Cleanup(func() { recorder.Close() }) // runs after the cleanup below
	pool := livePool{Pool: recorder, live: make(chan struct{})}
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:     key,
		Pool:       pool,
		Relays:     []string{url},
		MCPServer:  mcpServer,
		Info:       transport.ServerInfo{Name: "go-interop-server"},
		Encryption: s.mode,
		GiftWrap:   s.wrap,
		Logger:     slog.New(slog.NewTextHandler(t.Output(), nil)),

		NoRelayList: true, // the relay would keep one for every test
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ended := make(chan struct{})
	var runErr error // read it only after ended is closed
	go func() {
		defer close(ended)
		runErr = server.Run(ctx)
	}()
	t.Cleanup(func() { // ctx has ended by now, which stops the server
		<-ended
		if runErr != nil {
			t.Errorf("Run: %v", runErr)
		}
	})

	select {
	case <-pool.live:
	case <-ended:
		t.Fatalf("the server stopped before it was ready: %v", errors.Join(ctx.Err(), runErr))
	}
	return goServer{key: key, pubKey: pubKey, callers: callers, wire: recorder}
}

// tsClientResult is what ts/client.mjs prints.
type tsClientResult struct {
	Tools  []string `json:"tools"`
	Echo   string   `json:"echo"`
	Add    string   `json:"add"`
	Relays []string `json:"relays"` // that it reached the server through
}

// runTSClient runs ts/client.mjs with a new key against server, an npub or a hex public
// key. Each env entry has the form "CVM_STATELESS=1" and overrides the defaults.
func runTSClient(ctx context.Context, t *testing.T, server string, s settings, env ...string) tsClientResult {
	t.Helper()
	cmd := exec.CommandContext(ctx, "node", "ts/client.mjs", server)
	cmd.Env = append(os.Environ(),
		"CVM_CLIENT_SK="+signer.Generate().SecretHex,
		"CVM_RELAY="+relayURL,
		"CVM_STATELESS=0",
	)
	cmd.Env = append(cmd.Env, s.env()...)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stderr = t.Output()
	output, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("the TypeScript client did not finish in time: %v", ctx.Err())
	}
	if err != nil {
		t.Fatalf("the TypeScript client failed; it needs Node 22 or newer and `npm ci` in interop/ts: %v", err)
	}
	var result tsClientResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("the TypeScript client printed %q: %v", output, err)
	}
	return result
}
