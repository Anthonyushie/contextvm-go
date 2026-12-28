package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// These tests start real processes, so they run in real time, without synctest.

var testURLs = []string{"ws://test"}

// Environment variables that turn the test binary into the MCP server behind the gateway.
const (
	envServer  = "GATEWAY_TEST_SERVER"  // "tools", or "silent" for a server that never reads its stdin
	envDir     = "GATEWAY_TEST_DIR"     // where each server keeps a file while it runs
	envStarted = "GATEWAY_TEST_STARTED" // where each server leaves a file when it starts
	envStop    = "GATEWAY_TEST_STOP"    // how long the server takes to end after its stdin closed
)

func TestMain(m *testing.M) {
	if os.Getenv(envServer) != "" {
		if err := runTestServer(); err != nil {
			fmt.Fprintln(os.Stderr, "test server:", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// runTestServer serves over stdin and stdout until stdin closes. If something kills the server
// before that, its file stays.
func runTestServer() error {
	file := filepath.Join(os.Getenv(envDir), strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		return err
	}
	mark, err := os.CreateTemp(os.Getenv(envStarted), "") // not named after the pid, which can be used again
	if err != nil {
		return err
	}
	if err := mark.Close(); err != nil {
		return err
	}
	if os.Getenv(envServer) == "silent" {
		time.Sleep(time.Minute)
		return errors.New("nobody stopped the silent server")
	}
	stopTime, err := time.ParseDuration(os.Getenv(envStop))
	if err != nil {
		return err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	addTool(server, "pid", func(*mcp.CallToolRequest) (string, error) {
		return strconv.Itoa(os.Getpid()), nil
	})
	addTool(server, "running", func(*mcp.CallToolRequest) (string, error) {
		files, err := os.ReadDir(os.Getenv(envDir))
		return strconv.Itoa(len(files)), err
	})
	addTool(server, "env", func(*mcp.CallToolRequest) (string, error) {
		return strings.Join(os.Environ(), "\n"), nil
	})
	addTool(server, "crash", func(*mcp.CallToolRequest) (string, error) {
		os.Exit(3)
		return "", nil
	})
	addTool(server, "ask", func(req *mcp.CallToolRequest) (string, error) {
		for i := range 3 {
			progress := &mcp.ProgressNotificationParams{ProgressToken: req.Params.GetProgressToken(), Progress: float64(i)}
			if err := req.Session.NotifyProgress(context.Background(), progress); err != nil {
				return "", err
			}
		}
		answer, err := req.Session.Elicit(context.Background(), &mcp.ElicitParams{Message: "Go on?"})
		if err != nil {
			return "", err
		}
		return answer.Action, nil
	})
	var counted atomic.Int32
	addTool(server, "count", func(*mcp.CallToolRequest) (string, error) {
		return strconv.Itoa(int(counted.Add(1))), nil
	})
	addDemo(server)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	time.Sleep(stopTime)
	return os.Remove(file)
}

func addTool(server *mcp.Server, name string, answer func(*mcp.CallToolRequest) (string, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name}, func(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		text, err := answer(req)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, err
	})
}

// addDemo adds what the TypeScript SDK's src/__mocks__/mock-mcp-server.ts offers, and a prompt.
func addDemo(server *mcp.Server) {
	type numbers struct {
		A float64 `json:"a"`
		B float64 `json:"b"`
	}
	add := &mcp.Tool{Name: "add", Title: "Addition Tool", Description: "Add two numbers"}
	mcp.AddTool(server, add, func(_ context.Context, _ *mcp.CallToolRequest, in numbers) (*mcp.CallToolResult, any, error) {
		text := strconv.FormatFloat(in.A+in.B, 'g', -1, 64)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
	greeting := &mcp.ResourceTemplate{Name: "greeting", Title: "Greeting Resource", Description: "Dynamic greeting generator", URITemplate: "greeting://{name}"}
	server.AddResourceTemplate(greeting, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		text := "Hello, " + strings.TrimPrefix(uri, "greeting://") + "!"
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, Text: text}}}, nil
	})
	server.AddPrompt(&mcp.Prompt{Name: "greet"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{}, nil
	})
}

// serverPool is the gateway's side of the relay.
type serverPool struct {
	relay.Pool
	ready    chan struct{} // closes when the gateway receives requests
	delay    atomic.Int64  // nanoseconds before the relay confirms a message
	messages atomic.Int32  // from the gateway to its clients
}

func (p *serverPool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	events, err := p.Pool.Subscribe(ctx, urls, f)
	if err == nil {
		close(p.ready) // the gateway subscribes only once
	}
	return events, err
}

func (p *serverPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	err := p.Pool.Publish(ctx, urls, evt)
	if evt.Kind == core.KindMessage {
		p.messages.Add(1)
		time.Sleep(time.Duration(p.delay.Load()))
	}
	return err
}

// logBuffer collects log lines from several goroutines.
type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// running is a gateway that a test started.
type running struct {
	pool    *serverPool
	pubKey  nostr.PubKey
	dir     string // has one file for each test server that runs
	started string // directory with one file for each test server that ever started
	logs    *logBuffer
	stop    func() error // ends Run and returns its error
}

// start runs g until the test ends or stop is called. Without a Command, the test server is behind it.
func start(t *testing.T, g Gateway) running {
	t.Helper()
	r := running{
		pool: &serverPool{Pool: memrelay.New(), ready: make(chan struct{})},
		dir:  t.TempDir(), started: t.TempDir(), logs: &logBuffer{},
	}
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	if r.pubKey, err = key.GetPublicKey(t.Context()); err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	if g.Command == nil {
		// Without the variables in Env, the test binary would run all these tests again, and start more
		// and more of itself. With this argument, it runs none.
		g.Command = []string{os.Args[0], "-test.run=^$"}
		g.Env = slices.Concat([]string{envServer + "=tools", envStop + "=0s", envDir + "=" + r.dir, envStarted + "=" + r.started}, g.Env)
	}
	g.Server.Signer, g.Server.Pool, g.Server.Relays = key, r.pool, testURLs
	g.Server.Logger = slog.New(slog.NewTextHandler(r.logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	r.stop = sync.OnceValue(func() error {
		cancel()
		return <-done
	})
	t.Cleanup(func() {
		if err := r.stop(); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	select {
	case <-r.pool.ready:
	case <-time.After(10 * time.Second):
		t.Fatalf("the gateway does not listen: %s", r.logs)
	}
	return r
}

// clientOptions returns the options for a new client of the gateway.
func (r running) clientOptions(t *testing.T) transport.ClientOptions {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	return transport.ClientOptions{Signer: key, Pool: r.pool.Pool, Relays: testURLs, ServerPubKey: r.pubKey, Timeout: 15 * time.Second}
}

// newClient returns a transport for a new client of the gateway. It uses plaintext, so that
// r.pool.messages counts the answers.
func (r running) newClient(t *testing.T, stateless bool) *transport.ClientTransport {
	t.Helper()
	opts := r.clientOptions(t)
	opts.Encryption, opts.Stateless = core.EncryptionDisabled, stateless
	return newTransport(t, opts)
}

func newTransport(t *testing.T, opts transport.ClientOptions) *transport.ClientTransport {
	t.Helper()
	client, err := transport.NewClientTransport(opts)
	if err != nil {
		t.Fatalf("NewClientTransport: %v", err)
	}
	return client
}

// connect opens an MCP session for a new client. An empty version means the newest one.
func (r running) connect(t *testing.T, stateless bool, version string) *mcp.ClientSession {
	t.Helper()
	return openSession(t, r.newClient(t, stateless), version)
}

func openSession(t *testing.T, toServer mcp.Transport, version string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), toServer, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func call(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("calling %s: %v", tool, err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("calling %s returned %+v", tool, result)
	}
	return result.Content[0].(*mcp.TextContent).Text
}

// countFiles returns how many test servers left a file in dir, which is r.dir or r.started.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	return len(files)
}

// announcements waits until the relay has the gateway's events of these kinds, and returns their contents.
func (r running) announcements(t *testing.T, kinds ...nostr.Kind) map[nostr.Kind]string {
	t.Helper()
	events, err := r.pool.Pool.Subscribe(t.Context(), testURLs, nostr.Filter{Authors: []nostr.PubKey{r.pubKey}, Kinds: kinds})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	contents := make(map[nostr.Kind]string)
	timeout := time.After(15 * time.Second)
	for len(contents) < len(kinds) {
		select {
		case evt := <-events:
			contents[evt.Kind] = evt.Content
		case <-timeout:
			t.Fatalf("the relay only has the announcements %v, want the kinds %v", contents, kinds)
		}
	}
	return contents
}

// checkStopped checks that the gateway stops, and that every test server ended by itself.
func (r running) checkStopped(t *testing.T) {
	t.Helper()
	if err := r.stop(); err != nil {
		t.Errorf("Run: %v", err)
	}
	if left := countFiles(t, r.dir); left != 0 {
		t.Errorf("%d MCP servers did not end by themselves", left)
	}
}

// The example server with -stdio, behind an announced gateway.
func TestExampleServer(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "server")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", program, "../examples/server").CombinedOutput(); err != nil {
		t.Fatalf("building examples/server: %v\n%s", err, out)
	}
	const name = "Behind the gateway"
	r := start(t, Gateway{
		Command: []string{program, "-stdio", "-name", name},
		Server:  transport.ServerOptions{Announced: true},
	})

	tests := []struct {
		name          string
		stateless     bool
		version       string
		wantName      string // of the server in the MCP session
		wantVersion   string
		wantHandshake int32 // how many messages the gateway sent while the client connected
	}{
		{name: "stateful", wantName: name, wantVersion: "2026-07-28", wantHandshake: 1},
		{name: "stateful with an older MCP version", version: "2025-11-25", wantName: name, wantVersion: "2025-11-25", wantHandshake: 1},
		{name: "stateless", stateless: true, wantName: "Emulated-Stateless-Server", wantVersion: "2025-11-25"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := r.pool.messages.Load()
			session := r.connect(t, tt.stateless, tt.version)
			if got := session.InitializeResult(); got.ServerInfo.Name != tt.wantName || got.ProtocolVersion != tt.wantVersion {
				t.Errorf("the session has the server %q and MCP %s, want %q and %s", got.ServerInfo.Name, got.ProtocolVersion, tt.wantName, tt.wantVersion)
			}
			if got := r.pool.messages.Load() - before; got != tt.wantHandshake {
				t.Errorf("connecting took %d messages from the gateway, want %d", got, tt.wantHandshake)
			}

			if got := call(t, session, "echo", map[string]any{"message": "hi ⚡"}); got != "hi ⚡" {
				t.Errorf("echo = %q, want hi ⚡", got)
			}
			if got := call(t, session, "add", map[string]any{"a": 2, "b": 3}); got != "5" {
				t.Errorf("add = %q, want 5", got)
			}
			if got := r.pool.messages.Load() - before; got != tt.wantHandshake+2 {
				t.Errorf("the gateway sent %d messages, want %d: the answers to the client's requests", got, tt.wantHandshake+2)
			}
		})
	}

	// The announcement does not wait for clients, and clients do not wait for it.
	want := map[nostr.Kind]string{
		core.KindServerAnnouncement: `"name":"` + name + `"`, core.KindToolsList: `"name":"echo"`,
		core.KindResourcesList: `"name":"about"`, core.KindPromptsList: `"name":"greet"`,
	}
	for kind, content := range r.announcements(t, slices.Collect(maps.Keys(want))...) {
		if !strings.Contains(content, want[kind]) {
			t.Errorf("kind %d has %s, want %s in it", kind, content, want[kind])
		}
	}
	if err := r.stop(); err != nil {
		t.Errorf("Run: %v", err)
	}
	if logs := r.logs.String(); strings.Contains(logs, "level=ERROR") {
		t.Errorf("the gateway logged errors: %s", logs)
	}
}

// Every client has its own process, and all of them end with the gateway.
func TestProcessPerClient(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{})
	pids := make(map[string]bool)
	for _, stateless := range []bool{false, true, true} {
		session := r.connect(t, stateless, "")
		pid := call(t, session, "pid", nil)
		if again := call(t, session, "pid", nil); again != pid {
			t.Errorf("one client was served by the processes %s and %s", pid, again)
		}
		pids[pid] = true
	}
	if len(pids) != 3 {
		t.Errorf("3 clients were served by %d processes, want 3", len(pids))
	}
	r.checkStopped(t)
}

// There are never more processes than MaxSessions, even while an old one still ends.
func TestMaxSessions(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{
		Env:    []string{envStop + "=700ms"},
		Server: transport.ServerOptions{MaxSessions: 2},
	})
	first := r.connect(t, true, "")
	pid := call(t, first, "pid", nil)
	for i := range 3 {
		if got, want := call(t, r.connect(t, true, ""), "running", nil), strconv.Itoa(min(i+2, 2)); got != want {
			t.Errorf("%s processes run with client %d, want %s", got, i+2, want)
		}
	}
	// The first client lost its process, and gets a new one.
	if again := call(t, first, "pid", nil); again == pid {
		t.Error("the first client still has its process, although there was no place for it")
	}
	r.checkStopped(t)
}

// Requests from the MCP server, its progress and the client's answers also go through.
func TestBothWays(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{})
	var mu sync.Mutex
	var progress []float64
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			if req.Params.Message != "Go on?" {
				t.Errorf("the server asked %q", req.Params.Message)
			}
			return &mcp.ElicitResult{Action: "decline"}, nil
		},
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			progress = append(progress, req.Params.Progress)
		},
	})
	session, err := client.Connect(t.Context(), r.newClient(t, false), &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()
	params := &mcp.CallToolParams{Name: "ask"}
	params.SetProgressToken("token")
	result, err := session.CallTool(t.Context(), params)
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got := result.Content[0].(*mcp.TextContent).Text; got != "decline" {
		t.Errorf("the server got the answer %q, want decline", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []float64{0, 1, 2}; !slices.Equal(progress, want) {
		t.Errorf("progress = %v, want %v", progress, want)
	}
}

// A relay that is slow to confirm one answer does not hold up the others.
func TestSlowRelay(t *testing.T) {
	t.Parallel()
	const calls, delay = 6, time.Second
	r := start(t, Gateway{})
	session := r.connect(t, true, "")
	call(t, session, "pid", nil) // starts the process
	r.pool.delay.Store(int64(delay))

	begin := time.Now()
	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "pid"}); err != nil {
				t.Errorf("CallTool: %v", err)
			}
		})
	}
	wg.Wait()
	if took := time.Since(begin); took > calls*delay/2 {
		t.Errorf("%d calls at the same time took %v, as if the answers waited for each other", calls, took)
	}
}

// When an MCP server crashes, the client's next request starts another one.
func TestCrash(t *testing.T) {
	for _, stateless := range []bool{false, true} {
		t.Run("stateless "+strconv.FormatBool(stateless), func(t *testing.T) {
			t.Parallel()
			r := start(t, Gateway{})
			session := r.connect(t, stateless, "2025-11-25")
			pid := call(t, session, "pid", nil)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "crash"}); err == nil {
				t.Error("the call that crashed the server got an answer")
			}
			if logs := r.logs.String(); !strings.Contains(logs, "the MCP server stopped") || !strings.Contains(logs, "exit status 3") {
				t.Errorf("the log does not say that the MCP server stopped with status 3: %s", logs)
			}
			if again := call(t, session, "pid", nil); again == pid {
				t.Error("the crashed process still answers")
			}
		})
	}
}

// A server that does not read its stdin cannot keep the gateway from stopping, even if a message for
// it is stuck halfway.
func TestSilentServer(t *testing.T) {
	tests := []struct {
		name      string
		stateless bool
		message   string
	}{
		{name: "no answer to our handshake", stateless: true, message: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
		{name: "stuck message", message: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"text":"` + strings.Repeat("a", core.MaxContentSize/2) + `"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := start(t, Gateway{Env: []string{envServer + "=silent"}})
			conn, err := r.newClient(t, tt.stateless).Connect(t.Context())
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			defer conn.Close()
			msg, err := jsonrpc.DecodeMessage([]byte(tt.message))
			if err != nil {
				t.Fatalf("DecodeMessage: %v", err)
			}
			if err := conn.Write(t.Context(), msg); err != nil {
				t.Fatalf("Write: %v", err)
			}
			for begin := time.Now(); ; time.Sleep(20 * time.Millisecond) { // until the server runs
				if countFiles(t, r.dir) > 0 {
					break
				}
				if time.Since(begin) > 10*time.Second {
					t.Fatal("the MCP server did not start")
				}
			}

			begin := time.Now()
			if err := r.stop(); err != nil {
				t.Errorf("Run: %v", err)
			}
			if took := time.Since(begin); took < stopWait || took >= core.ShutdownTimeout {
				t.Errorf("Run ended after %v, want between %v and %v", took, stopWait, core.ShutdownTimeout)
			}
		})
	}
}

// The MCP server does not see our secrets.
func TestEnvironment(t *testing.T) {
	t.Setenv("CVM_SERVER_SK", "our-secret-key")
	t.Setenv("OTHER_SECRET", "our-other-secret")
	r := start(t, Gateway{Env: []string{"FOR_THE_SERVER=yes"}})
	env := call(t, r.connect(t, true, ""), "env", nil)
	if strings.Contains(env, "secret") {
		t.Error("the MCP server sees our secrets")
	}
	if !strings.Contains(env, "FOR_THE_SERVER=yes") || !strings.Contains(strings.ToUpper(env), "PATH=") {
		t.Error("the MCP server does not see PATH or the variables in Env")
	}
}

func TestRunChecksOptions(t *testing.T) {
	command := []string{os.Args[0]}
	tests := []struct {
		name string
		g    Gateway
		want string
	}{
		{name: "no command", want: "Command is empty"},
		{name: "unknown command", g: Gateway{Command: []string{"no-such-program"}}, want: "no-such-program"},
		{name: "MCPServer", g: Gateway{Command: command, Server: transport.ServerOptions{MCPServer: mcp.NewServer(&mcp.Implementation{}, nil)}}, want: "have to be empty"},
		{
			name: "OnSession",
			g: Gateway{Command: command, Server: transport.ServerOptions{
				OnSession: func(context.Context, nostr.PubKey, mcp.Transport, bool) error { return nil },
			}},
			want: "have to be empty",
		},
		{name: "Upstream", g: Gateway{Command: command, Server: transport.ServerOptions{Upstream: func(context.Context) mcp.Transport { return nil }}}, want: "have to be empty"},
		{name: "no signer", g: Gateway{Command: command}, want: "Signer is missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.g.Run(t.Context())
			if err == nil || !strings.HasPrefix(err.Error(), "running gateway: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Run returned %v, want %q", err, tt.want)
			}
		})
	}
}

func TestHandshake(t *testing.T) {
	const (
		answer = `{"jsonrpc":"2.0","id":"contextvm-go-gateway","result":{}}`
		log    = `{"jsonrpc":"2.0","method":"notifications/message","params":{}}`
	)
	tests := []struct {
		name    string
		answers []string // what the MCP server sends after it got initialize
		closes  bool     // it stops after that
		wantErr string
		waits   time.Duration
	}{
		{name: "answer", answers: []string{answer}},
		{name: "other messages first", answers: []string{log, `{"jsonrpc":"2.0","id":"other","result":{}}`, answer}},
		{name: "refused", answers: []string{`{"jsonrpc":"2.0","id":"contextvm-go-gateway","error":{"code":-32602,"message":"bad version"}}`}, wantErr: "bad version"},
		{name: "server stops", answers: []string{log}, closes: true, wantErr: "waiting for the answer"},
		{name: "no answer", wantErr: context.DeadlineExceeded.Error(), waits: handshakeTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ours, theirs := mcp.NewInMemoryTransports()
				upstream, err := ours.Connect(t.Context())
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				server, err := theirs.Connect(t.Context())
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				defer upstream.Close()
				defer server.Close()
				result := make(chan error, 1)
				begin := time.Now()
				go func() { result <- handshake(t.Context(), upstream) }()

				msg, err := server.Read(t.Context())
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				var params mcp.InitializeParams
				if err := json.Unmarshal(msg.(*jsonrpc.Request).Params, &params); err != nil {
					t.Fatalf("parsing the params: %v", err)
				}
				if !core.IsRequest(msg) || core.Method(msg) != "initialize" || params.ProtocolVersion != "2025-11-25" || params.ClientInfo == nil {
					t.Errorf("the first message is %+v, want initialize", msg)
				}
				for _, text := range tt.answers {
					answer, err := jsonrpc.DecodeMessage([]byte(text))
					if err != nil {
						t.Fatalf("DecodeMessage: %v", err)
					}
					if err := server.Write(t.Context(), answer); err != nil {
						t.Fatalf("Write: %v", err)
					}
				}
				if tt.closes {
					server.Close()
				}
				if tt.wantErr == "" {
					msg, err := server.Read(t.Context())
					if err != nil || !core.IsNotification(msg) || core.Method(msg) != "notifications/initialized" {
						t.Errorf("the second message is %+v (%v), want notifications/initialized", msg, err)
					}
				}
				err = <-result
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("handshake returned %v, want %q", err, tt.wantErr)
				}
				if waited := time.Since(begin); waited != tt.waits {
					t.Errorf("handshake took %v, want %v", waited, tt.waits)
				}
			})
		})
	}
}
