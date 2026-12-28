//go:build integration

package transport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay"
)

const (
	relayAddress = "localhost:3334"
	relaySource  = "../../contextvm-relay" // TestRelayRestart starts a relay of its own from here
)

// requireRelay fails the test when the local relay is not running, and returns its url.
func requireRelay(t *testing.T) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relayAddress, 5*time.Second)
	if err != nil {
		t.Fatalf("no relay is running (start it with `go run .` in ../contextvm-relay): %v", err)
	}
	conn.Close()
	return "ws://" + relayAddress
}

// newNostrPool returns a pool of its own for one side, like in separate programs.
func newNostrPool(t *testing.T) *relay.NostrPool {
	t.Helper()
	pool := relay.NewNostrPool()
	t.Cleanup(func() { pool.Close() })
	return pool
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

// startRealServer runs a server on the relay at url until the test ends. Its echo
// tool answers after a random time, so that responses overtake each other.
func startRealServer(t *testing.T, url string) (*Server, nostr.PubKey) {
	t.Helper()
	pool := livePool{Pool: newNostrPool(t), live: make(chan struct{})}
	opts := serverOptions(t, pool)
	opts.NoRelayList = true // the relay would keep one for every test
	opts.Relays = []string{url}
	opts.Logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	opts.MCPServer.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				time.Sleep(rand.N(50 * time.Millisecond))
			}
			return next(ctx, method, req)
		}
	})
	server, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	serverKey, err := opts.Signer.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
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
	}
	return server, serverKey
}

// realClient is an MCP client with its own key and pool.
type realClient struct {
	session *mcp.ClientSession
	pubKey  nostr.PubKey
}

// connectRealClient connects a new client to server. An empty version means the newest.
func connectRealClient(t *testing.T, url string, server nostr.PubKey, version string) realClient {
	t.Helper()
	opts := testOptions(t, newNostrPool(t), server)
	opts.Relays = []string{url}
	pubKey, err := opts.Signer.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "integration-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), newTransport(t, opts), &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return realClient{session: session, pubKey: pubKey}
}

func TestGoClientToGoServer(t *testing.T) {
	url := requireRelay(t)
	_, serverKey := startRealServer(t, url)
	for _, version := range []string{"2025-11-25", "2026-07-28"} { // initialize handshake, server/discover
		t.Run(version, func(t *testing.T) {
			client := connectRealClient(t, url, serverKey, version)
			info := client.session.InitializeResult()
			if info.ProtocolVersion != version || info.ServerInfo == nil || info.ServerInfo.Name != "test-server" {
				t.Errorf("connected to %+v with version %s, want test-server with %s", info.ServerInfo, info.ProtocolVersion, version)
			}

			list, err := client.session.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			var tools []string
			for _, tool := range list.Tools {
				tools = append(tools, tool.Name)
			}
			if want := []string{"echo", "wait", "whoami"}; !slices.Equal(tools, want) {
				t.Errorf("tools = %v, want %v", tools, want)
			}

			message := `"quotes", ünïcödé, 日本 and ⚡`
			if got := callText(t, client.session, "echo", map[string]any{"message": message}); got != message {
				t.Errorf("echo = %q, want %q", got, message)
			}
			if got := callText(t, client.session, "whoami", nil); got != client.pubKey.Hex() {
				t.Errorf("the tool saw session id %q, want the client's public key", got)
			}
		})
	}
}

// callConcurrently makes calls to echo at the same time, each with its own message,
// and checks that every call gets its own answer.
func callConcurrently(t *testing.T, name string, session *mcp.ClientSession, calls int) {
	var wg sync.WaitGroup
	for call := range calls {
		wg.Go(func() {
			message := fmt.Sprintf("call %d of %s", call, name)
			if got := callText(t, session, "echo", map[string]any{"message": message}); got != message {
				t.Errorf("%q was answered with %q", message, got)
			}
		})
	}
	wg.Wait()
}

// Every client counts its JSON-RPC ids from 1, so the same ids are in use by all
// clients at the same time.
func TestConcurrentClients(t *testing.T) {
	const (
		clients = 5
		calls   = 20 // of each client
	)
	url := requireRelay(t)
	server, serverKey := startRealServer(t, url)
	versions := []string{"2025-11-25", "2026-07-28"}
	var connected []realClient
	for i := range clients {
		connected = append(connected, connectRealClient(t, url, serverKey, versions[i%len(versions)]))
	}

	var wg sync.WaitGroup
	for i, client := range connected {
		wg.Go(func() { callConcurrently(t, fmt.Sprintf("client %d", i), client.session, calls) })
	}
	wg.Wait()
	if open := server.openSessions(); open != clients {
		t.Errorf("%d sessions are open, want %d", open, clients)
	}
}

// testRelay is a relay that only one test uses, so that the test can stop it.
type testRelay struct {
	url     string
	program string
	port    string
	folder  string // where it keeps its data
	cmd     *exec.Cmd
}

// buildTestRelay builds the relay from relaySource, and picks a free port.
func buildTestRelay(t *testing.T) *testRelay {
	t.Helper()
	if _, err := os.Stat(relaySource); err != nil {
		t.Fatalf("this test starts its own relay and needs its source in ../contextvm-relay: %v", err)
	}
	folder := t.TempDir()
	program := filepath.Join(folder, "relay.exe") // Linux and macOS do not mind the .exe
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", program, ".")
	build.Dir = relaySource
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the relay: %v\n%s", err, output)
	}

	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("looking for a free port: %v", err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("looking for a free port: %v", err)
	}
	r := &testRelay{url: "ws://localhost:" + port, program: program, port: port, folder: folder}
	t.Cleanup(r.stop)
	return r
}

// start returns once the relay accepts connections.
func (r *testRelay) start(t *testing.T) {
	t.Helper()
	r.cmd = exec.Command(r.program, "-port", r.port)
	r.cmd.Dir = r.folder
	r.cmd.Env = append(os.Environ(), "CVM_HEARTBEAT_ENABLED=false")
	r.cmd.Stdout = t.Output()
	r.cmd.Stderr = t.Output()
	if err := r.cmd.Start(); err != nil {
		r.cmd = nil
		t.Fatalf("starting the relay: %v", err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		conn, err := net.Dial("tcp", "localhost:"+r.port)
		if err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the relay does not accept connections: %v", err)
		}
	}
}

// stop kills the relay, as a crash would. It does nothing if the relay is not running.
func (r *testRelay) stop() {
	if r.cmd == nil {
		return
	}
	r.cmd.Process.Kill()
	r.cmd.Wait()
	r.cmd = nil
}

// waitUntilAnswered calls echo until a call works. A call can get lost while the
// server has not subscribed again: the relay does not store requests.
func waitUntilAnswered(t *testing.T, session *mcp.ClientSession) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "are you there?"}})
		cancel()
		if err == nil {
			return
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CallTool: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no call works 30 s after the relay came back: %v", err)
		}
	}
}

// The relay crashes and comes back. Both sides subscribe again by themselves, and
// the sessions go on where they were.
func TestRelayRestart(t *testing.T) {
	testRelay := buildTestRelay(t)
	testRelay.start(t)
	server, serverKey := startRealServer(t, testRelay.url)
	clients := map[string]realClient{
		"client with a handshake":     connectRealClient(t, testRelay.url, serverKey, "2025-11-25"),
		"client with server/discover": connectRealClient(t, testRelay.url, serverKey, "2026-07-28"),
	}
	before := make(map[string]*serverConn)
	for name, client := range clients {
		callConcurrently(t, name, client.session, 5)
		before[name] = server.connection(client.pubKey)
	}

	testRelay.stop()
	if conn, err := net.Dial("tcp", "localhost:"+testRelay.port); err == nil {
		conn.Close()
		t.Fatal("the relay still accepts connections after it was stopped")
	}
	time.Sleep(3 * time.Second) // until both sides tried to reconnect and failed
	testRelay.start(t)
	back := time.Now()

	for name, client := range clients {
		waitUntilAnswered(t, client.session)
		t.Logf("%s: calls work again after %v", name, time.Since(back).Round(10*time.Millisecond))
	}
	for name, client := range clients {
		callConcurrently(t, name, client.session, 20)
		if before[name] == nil || server.connection(client.pubKey) != before[name] {
			t.Errorf("%s: the server has a new session for it, want the one from before the restart", name)
		}
	}
	callConcurrently(t, "new client", connectRealClient(t, testRelay.url, serverKey, "").session, 5)
}
