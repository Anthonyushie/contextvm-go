package proxy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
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

var testURLs = []string{"ws://test"}

func newKey(t *testing.T) (nostr.Keyer, nostr.PubKey) {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	pubKey, err := key.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	return key, pubKey
}

// newMCPServer has a tool that answers, and one that sends progress and asks the client something.
func newMCPServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Message string `json:"message"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
		return textResult(args.Message), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "ask"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		for i := range 3 {
			progress := &mcp.ProgressNotificationParams{ProgressToken: req.Params.GetProgressToken(), Progress: float64(i)}
			if err := req.Session.NotifyProgress(ctx, progress); err != nil {
				return nil, nil, err
			}
		}
		answer, err := req.Session.Elicit(ctx, &mcp.ElicitParams{Message: "Go on?"})
		if err != nil {
			return nil, nil, err
		}
		return textResult(answer.Action), nil, nil
	})
	return server
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// startServer runs a Go server on pool until the test ends, and returns the options for its clients.
func startServer(t *testing.T, pool relay.Pool, encryption core.EncryptionMode) transport.ClientOptions {
	t.Helper()
	serverKey, serverPubKey := newKey(t)
	server, err := transport.NewServer(transport.ServerOptions{
		Signer: serverKey, Pool: pool, Relays: testURLs, MCPServer: newMCPServer(),
		Encryption: encryption, NoRelayList: true, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Run(t.Context()) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("the server's Run: %v", err)
		}
	})
	synctest.Wait() // until Run has subscribed

	clientKey, _ := newKey(t)
	return transport.ClientOptions{
		Signer: clientKey, Pool: pool, Relays: testURLs, ServerPubKey: serverPubKey,
		Encryption: encryption, Logger: slog.New(slog.DiscardHandler),
	}
}

// startProxy runs a proxy. It returns the local client's side of it, and Run's result.
func startProxy(ctx context.Context, remote transport.ClientOptions) (mcp.Transport, <-chan error) {
	clientSide, proxySide := mcp.NewInMemoryTransports()
	result := make(chan error, 1)
	go func() { result <- Run(ctx, proxySide, remote) }()
	return clientSide, result
}

// rawClient starts a proxy and returns the local client's connection to it, for tests that decide
// about every message themselves.
func rawClient(t *testing.T, remote transport.ClientOptions) (mcp.Connection, <-chan error) {
	t.Helper()
	clientSide, result := startProxy(t.Context(), remote)
	conn, err := clientSide.Connect(t.Context())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, result
}

func write(t *testing.T, conn mcp.Connection, text string) {
	t.Helper()
	msg, err := jsonrpc.DecodeMessage([]byte(text))
	if err != nil {
		t.Fatalf("DecodeMessage: %v", err)
	}
	if err := conn.Write(t.Context(), msg); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

func read(t *testing.T, conn mcp.Connection) string {
	t.Helper()
	msg, err := conn.Read(t.Context())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	text, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		t.Fatalf("EncodeMessage: %v", err)
	}
	return string(text)
}

// testPool lets a test decide what happens to the messages that the proxy publishes.
type testPool struct {
	relay.Pool
	before func(ctx context.Context, content string) error // runs before a message is published

	mu        sync.Mutex
	published []string // contents, in order
	closed    bool     // the subscription has ended
}

func (p *testPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if p.before != nil {
		if err := p.before(ctx, evt.Content); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.published = append(p.published, evt.Content)
	p.mu.Unlock()
	return p.Pool.Publish(ctx, urls, evt)
}

func (p *testPool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	context.AfterFunc(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed = true
	})
	return p.Pool.Subscribe(ctx, urls, f)
}

func (p *testPool) contents() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.published)
}

func (p *testPool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// An MCP client uses the remote server as if it were a local one.
func TestProxy(t *testing.T) {
	tests := []struct {
		name        string
		encryption  core.EncryptionMode
		stateless   bool
		version     string // empty means the newest one
		wantName    string // of the server in the MCP session
		wantVersion string
	}{
		{name: "stateful", wantName: "test-server", wantVersion: "2026-07-28"},
		{name: "stateful with an older MCP version", version: "2025-11-25", wantName: "test-server", wantVersion: "2025-11-25"},
		{name: "stateless", stateless: true, wantName: "Emulated-Stateless-Server", wantVersion: "2025-11-25"},
		{name: "encrypted", encryption: core.EncryptionRequired, wantName: "test-server", wantVersion: "2026-07-28"},
		{name: "plaintext", encryption: core.EncryptionDisabled, wantName: "test-server", wantVersion: "2026-07-28"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				remote := startServer(t, memrelay.New(), tt.encryption)
				remote.Stateless = tt.stateless
				clientSide, result := startProxy(t.Context(), remote)

				client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
				session, err := client.Connect(t.Context(), clientSide, &mcp.ClientSessionOptions{ProtocolVersion: tt.version})
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				if got := session.InitializeResult(); got.ServerInfo.Name != tt.wantName || got.ProtocolVersion != tt.wantVersion {
					t.Errorf("the session has the server %q and MCP %s, want %q and %s", got.ServerInfo.Name, got.ProtocolVersion, tt.wantName, tt.wantVersion)
				}
				tools, err := session.ListTools(t.Context(), nil)
				if err != nil {
					t.Fatalf("ListTools: %v", err)
				}
				if len(tools.Tools) != 2 {
					t.Errorf("the client sees %d tools, want 2", len(tools.Tools))
				}
				call, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "hi ⚡"}})
				if err != nil {
					t.Fatalf("CallTool: %v", err)
				}
				if got := call.Content[0].(*mcp.TextContent).Text; got != "hi ⚡" {
					t.Errorf("echo = %q, want hi ⚡", got)
				}

				if err := session.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
				if err := <-result; err != nil {
					t.Errorf("Run returned %v after the client closed the session", err)
				}
			})
		})
	}
}

// Requests from the server, its progress and the client's answers also go through.
func TestBothWays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientSide, result := startProxy(t.Context(), startServer(t, memrelay.New(), core.EncryptionOptional))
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
		session, err := client.Connect(t.Context(), clientSide, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		params := &mcp.CallToolParams{Name: "ask"}
		params.SetProgressToken("token")
		call, err := session.CallTool(t.Context(), params)
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if got := call.Content[0].(*mcp.TextContent).Text; got != "decline" {
			t.Errorf("the server got the answer %q, want decline", got)
		}
		mu.Lock()
		if want := []float64{0, 1, 2}; !slices.Equal(progress, want) {
			t.Errorf("progress = %v, want %v", progress, want)
		}
		mu.Unlock()
		session.Close()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
}

// The proxy does not change messages, and what it writes is only JSON-RPC, one message per line. It
// uses the same kind of connection as with a real stdin and stdout.
func TestOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			request      = `{"jsonrpc":"2.0","id":"a-1","method":"custom/method","params":{"z":1.50,"a":"⚡","_meta":{"x":[null]}}}`
			notification = `{"jsonrpc":"2.0","method":"custom/note","params":{"b":2,"a":1}}`
			refused      = `{"jsonrpc":"2.0","id":7,"method":"refused"}`
			answer       = `{"jsonrpc":"2.0","id":"a-1","result":{"z":2.50,"a":"⚡"}}`
			fromServer   = `{"jsonrpc":"2.0","method":"custom/news","params":{"d":4,"c":3}}`
		)
		serverKey, serverPubKey := newKey(t)
		clientKey, clientPubKey := newKey(t)
		pool := &testPool{Pool: memrelay.New(), before: func(_ context.Context, content string) error {
			if content == refused {
				return errors.New("the relay refused it")
			}
			return nil
		}}
		var logs strings.Builder // only read after Run has returned
		remote := transport.ClientOptions{
			Signer: clientKey, Pool: pool, Relays: testURLs, ServerPubKey: serverPubKey, Encryption: core.EncryptionDisabled,
			Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		}
		requests, err := pool.Pool.Subscribe(t.Context(), testURLs, nostr.Filter{Tags: nostr.TagMap{"p": {serverPubKey.Hex()}}})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}

		stdin, toStdin := io.Pipe()
		fromStdout, stdout := io.Pipe()
		result := make(chan error, 1)
		go func() { result <- Run(t.Context(), &mcp.IOTransport{Reader: stdin, Writer: stdout}, remote) }()
		var lines []string
		output := make(chan struct{})
		go func() {
			defer close(output)
			for scanner := bufio.NewScanner(fromStdout); scanner.Scan(); {
				lines = append(lines, scanner.Text())
			}
		}()
		sendLine := func(line string) {
			if _, err := io.WriteString(toStdin, line+"\n"); err != nil {
				t.Fatalf("writing to stdin: %v", err)
			}
			synctest.Wait()
		}

		sendLine(request)
		requestEvent := <-requests
		if requestEvent.Content != request {
			t.Errorf("the server got %s, want %s", requestEvent.Content, request)
		}
		sendLine(notification)
		if evt := <-requests; evt.Content != notification {
			t.Errorf("the server got %s, want %s", evt.Content, notification)
		}
		sendLine(refused)
		for _, m := range []struct{ content, answers string }{{fromServer, ""}, {answer, requestEvent.ID.Hex()}} {
			var tags [][]string
			if m.answers != "" {
				tags = append(tags, []string{core.TagEvent, m.answers})
			}
			evt, err := signer.Sign(t.Context(), serverKey, core.NewMessageTemplate(clientPubKey.Hex(), m.content, tags...))
			if err != nil {
				t.Fatalf("Sign: %v", err)
			}
			if err := pool.Pool.Publish(t.Context(), testURLs, evt); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			synctest.Wait()
		}

		toStdin.Close()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
		<-output
		if len(lines) != 3 || lines[1] != fromServer || lines[2] != answer {
			t.Fatalf("the proxy wrote %q, want an error, %s and %s", lines, fromServer, answer)
		}
		msg, err := jsonrpc.DecodeMessage([]byte(lines[0]))
		if err != nil {
			t.Fatalf("DecodeMessage: %v", err)
		}
		response, ok := msg.(*jsonrpc.Response)
		var wireErr *jsonrpc.Error
		if !ok || response.ID.Raw() != int64(7) || !errors.As(response.Error, &wireErr) ||
			wireErr.Code != core.CodeServerError || !strings.Contains(wireErr.Message, "the relay refused it") {
			t.Errorf("the answer to the refused request is %s, want an error for the id 7", lines[0])
		}
		for _, want := range []string{"proxy is running", "could not send a message to the server"} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log does not have %q: %s", want, logs.String())
			}
		}
	})
}

// If a notification cannot be sent, the proxy goes on without it.
func TestLostNotification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		remote := startServer(t, memrelay.New(), core.EncryptionDisabled)
		remote.Stateless = true
		remote.Pool = &testPool{Pool: remote.Pool, before: func(_ context.Context, content string) error {
			if strings.Contains(content, "custom/note") {
				return errors.New("the relay refused it")
			}
			return nil
		}}
		conn, _ := rawClient(t, remote)
		write(t, conn, `{"jsonrpc":"2.0","method":"custom/note"}`)
		write(t, conn, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		if got, want := read(t, conn), `{"jsonrpc":"2.0","id":1,"result":{}}`; got != want {
			t.Errorf("the client got %s, want %s", got, want)
		}
	})
}

// A request that a relay is slow to accept does not hold up the others.
func TestSlowRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		remote := startServer(t, memrelay.New(), core.EncryptionDisabled)
		remote.Stateless = true
		remote.Pool = &testPool{Pool: remote.Pool, before: func(_ context.Context, content string) error {
			if strings.Contains(content, `"id":1,`) {
				time.Sleep(10 * time.Second)
			}
			return nil
		}}
		conn, _ := rawClient(t, remote)
		begin := time.Now()
		write(t, conn, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		synctest.Wait() // until the first request is on its way
		write(t, conn, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
		for _, want := range []struct {
			text string
			took time.Duration
		}{{`{"jsonrpc":"2.0","id":2,"result":{}}`, 0}, {`{"jsonrpc":"2.0","id":1,"result":{}}`, 10 * time.Second}} {
			if got := read(t, conn); got != want.text || time.Since(begin) != want.took {
				t.Errorf("the client got %s after %v, want %s after %v", got, time.Since(begin), want.text, want.took)
			}
		}
	})
}

// A request does not overtake the notification before it. Otherwise, the server could get a request
// before notifications/initialized, and would refuse it.
func TestOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		remote := startServer(t, memrelay.New(), core.EncryptionDisabled)
		pool := &testPool{Pool: remote.Pool, before: func(_ context.Context, content string) error {
			if strings.Contains(content, "notifications/initialized") {
				time.Sleep(time.Second)
			}
			return nil
		}}
		remote.Pool = pool
		conn, _ := rawClient(t, remote)
		messages := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0.0"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		}
		write(t, conn, messages[0])
		read(t, conn)
		write(t, conn, messages[1])
		write(t, conn, messages[2])
		if got := read(t, conn); !strings.Contains(got, `"name":"echo"`) {
			t.Errorf("the client got %s, want the list of tools", got)
		}
		if got := pool.contents(); !slices.Equal(got, messages) {
			t.Errorf("the proxy published %q, want %q", got, messages)
		}
	})
}

// When one side ends, Run closes the other one, and does not wait for open requests.
func TestEnd(t *testing.T) {
	tests := []struct {
		name    string
		end     func(client mcp.Connection, pool relay.Pool, cancel context.CancelFunc)
		wantErr string
	}{
		{name: "the client closes", end: func(client mcp.Connection, _ relay.Pool, _ context.CancelFunc) { client.Close() }},
		{name: "ctx ends", end: func(_ mcp.Connection, _ relay.Pool, cancel context.CancelFunc) { cancel() }},
		{
			name:    "the connection to the server ends",
			end:     func(_ mcp.Connection, pool relay.Pool, _ context.CancelFunc) { pool.Close() },
			wantErr: "running proxy: the connection to the server ended",
		},
	}
	for _, tt := range tests {
		for _, open := range []bool{false, true} {
			name := tt.name
			if open {
				name += " with an open request"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// The server does not exist. So with a relay that takes its time, a request stays open.
					key, _ := newKey(t)
					_, serverPubKey := newKey(t)
					pool := &testPool{Pool: memrelay.New(), before: func(ctx context.Context, _ string) error {
						<-ctx.Done()
						return ctx.Err()
					}}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					clientSide, result := startProxy(ctx, transport.ClientOptions{
						Signer: key, Pool: pool, Relays: testURLs, ServerPubKey: serverPubKey, Logger: slog.New(slog.DiscardHandler),
					})
					client, err := clientSide.Connect(t.Context())
					if err != nil {
						t.Fatalf("Connect: %v", err)
					}
					defer client.Close()
					if open {
						write(t, client, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
					}
					synctest.Wait()

					begin := time.Now()
					tt.end(client, pool.Pool, cancel)
					err = <-result
					if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.wantErr)) {
						t.Errorf("Run returned %v, want %q", err, tt.wantErr)
					}
					if took := time.Since(begin); took != 0 {
						t.Errorf("Run ended after %v, want at once", took)
					}
					synctest.Wait()
					if !pool.isClosed() {
						t.Error("the connection to the server is still open")
					}
					if msg, err := client.Read(t.Context()); err == nil {
						t.Errorf("the client's connection is still open: it got %v", msg)
					}
				})
			})
		}
	}
}

func TestInvalidInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdin, toStdin := io.Pipe()
		result := make(chan error, 1)
		remote := startServer(t, memrelay.New(), core.EncryptionDisabled)
		go func() {
			result <- Run(t.Context(), &mcp.IOTransport{Reader: stdin, Writer: nopCloser{io.Discard}}, remote)
		}()
		if _, err := io.WriteString(toStdin, "hello\n"); err != nil {
			t.Fatalf("writing to stdin: %v", err)
		}
		if err := <-result; err == nil || !strings.HasPrefix(err.Error(), "running proxy: reading from the local client: ") {
			t.Errorf("Run returned %v, want an error about the local client", err)
		}
	})
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// stuck is a stdin or stdout that blocks until the test releases it, even when it gets closed.
type stuck chan struct{}

func (s stuck) Read([]byte) (int, error)  { <-s; return 0, io.EOF }
func (s stuck) Write([]byte) (int, error) { <-s; return 0, io.ErrClosedPipe }
func (s stuck) Close() error              { <-s; return nil }

// A stuck stdin or stdout does not keep the program from ending.
func TestStuckClient(t *testing.T) {
	tests := []struct {
		name  string
		stdin string // what the client sends, or empty for a stdin that is stuck
	}{
		{name: "stdin"},
		{name: "stdout", stdin: `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				blocked := make(stuck)
				defer close(blocked)
				local := &mcp.IOTransport{Reader: blocked, Writer: blocked}
				if tt.stdin != "" {
					stdin, toStdin := io.Pipe()
					defer toStdin.Close()
					go io.WriteString(toStdin, tt.stdin)
					local.Reader = stdin
				}
				remote := startServer(t, memrelay.New(), core.EncryptionDisabled)
				remote.Stateless = true
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- Run(ctx, local, remote) }()
				synctest.Wait()

				begin := time.Now()
				cancel()
				if err := <-result; err != nil {
					t.Errorf("Run: %v", err)
				}
				if took := time.Since(begin); took != closeWait {
					t.Errorf("Run ended after %v, want %v", took, closeWait)
				}
			})
		})
	}
}

// failingTransport cannot connect.
type failingTransport struct{}

func (failingTransport) Connect(context.Context) (mcp.Connection, error) {
	return nil, errors.New("no stdin")
}

func TestStartErrors(t *testing.T) {
	key, pubKey := newKey(t)
	closedPool := memrelay.New()
	closedPool.Close()
	pool := &testPool{Pool: memrelay.New()}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	inMemory, _ := mcp.NewInMemoryTransports()
	options := func(pool relay.Pool) transport.ClientOptions {
		return transport.ClientOptions{
			Signer: key, Pool: pool, Relays: testURLs, ServerPubKey: pubKey, Logger: slog.New(slog.DiscardHandler),
		}
	}
	tests := []struct {
		name    string
		ctx     context.Context
		local   mcp.Transport
		remote  transport.ClientOptions
		wantErr string // empty means none
	}{
		{name: "no local transport", ctx: t.Context(), remote: options(pool), wantErr: "local is missing"},
		{name: "no signer", ctx: t.Context(), local: inMemory, remote: transport.ClientOptions{}, wantErr: "Signer is missing"},
		{name: "no relay", ctx: t.Context(), local: inMemory, remote: options(closedPool), wantErr: "the relay pool is closed"},
		{name: "ctx has ended", ctx: ended, local: inMemory, remote: options(pool)},
		{name: "local fails", ctx: t.Context(), local: failingTransport{}, remote: options(pool), wantErr: "connecting to the local client: no stdin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Run(tt.ctx, tt.local, tt.remote)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("Run returned %v, want no error", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), "running proxy: ") || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Run returned %v, want %q", err, tt.wantErr)
			}
		})
	}
}
