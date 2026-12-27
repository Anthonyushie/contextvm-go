package transport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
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
)

const (
	initialize  = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
	initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
)

// newMCPServer returns an MCP server with three tools: echo returns its message,
// whoami returns the session id, and wait returns after the given seconds.
func newMCPServer() *mcp.Server {
	type echoInput struct {
		Message string `json:"message"`
	}
	type waitInput struct {
		Seconds int `json:"seconds"`
	}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
		return text(in.Message), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "whoami"}, func(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return text(req.Session.ID()), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "wait"}, func(ctx context.Context, _ *mcp.CallToolRequest, in waitInput) (*mcp.CallToolResult, any, error) {
		select {
		case <-time.After(time.Duration(in.Seconds) * time.Second):
			return text("done"), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	})
	return server
}

func serverOptions(t *testing.T, pool relay.Pool) ServerOptions {
	t.Helper()
	k, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	return ServerOptions{
		Signer:     k,
		Pool:       pool,
		Relays:     testURLs,
		MCPServer:  newMCPServer(),
		Encryption: core.EncryptionDisabled,
		Logger:     slog.New(slog.DiscardHandler),
	}
}

// startServer runs a server until the test ends, and returns its public key.
func startServer(t *testing.T, opts ServerOptions) (*Server, nostr.PubKey) {
	t.Helper()
	server, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	pubKey, err := opts.Signer.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Run(t.Context()) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
		if open := server.openSessions(); open != 0 {
			t.Errorf("%d sessions are still open after Run", open)
		}
	})
	synctest.Wait() // until Run has subscribed
	return server, pubKey
}

func (s *Server) openSessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// send publishes content to server as one event, and returns that event.
func (p *peer) send(t *testing.T, server nostr.PubKey, content string) nostr.Event {
	t.Helper()
	evt := p.event(t, nostr.Event{PubKey: server}, core.KindMessage, content)
	if err := p.pool.Publish(t.Context(), testURLs, evt); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	return evt
}

// receive returns the events that arrive within a second.
func (p *peer) receive(t *testing.T) []nostr.Event {
	t.Helper()
	var got []nostr.Event
	timeout := time.After(time.Second)
	for {
		select {
		case evt := <-p.events:
			got = append(got, evt)
		case <-timeout:
			return got
		}
	}
}

// receiveOne returns the only event that arrives within a second.
func (p *peer) receiveOne(t *testing.T) nostr.Event {
	t.Helper()
	got := p.receive(t)
	if len(got) != 1 {
		t.Fatalf("received %d events, want 1: %v", len(got), got)
	}
	return got[0]
}

func toolCall(id any, name, arguments string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%#v,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, name, arguments)
}

func toolResult(id any, text string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%#v,"result":{"content":[{"type":"text","text":%q}]}}`, id, text)
}

func refused(id any, message string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%#v,"error":{"code":-32000,"message":%q}}`, id, message)
}

func contents(events []nostr.Event) []string {
	var got []string
	for _, evt := range events {
		got = append(got, evt.Content)
	}
	return got
}

func TestNewServerChecksOptions(t *testing.T) {
	onSession := func(context.Context, nostr.PubKey, mcp.Transport, bool) error { return nil }
	tests := []struct {
		name    string
		change  func(*ServerOptions)
		wantErr string // empty if the options are valid
	}{
		{name: "valid", change: func(o *ServerOptions) {}},
		{name: "only OnSession", change: func(o *ServerOptions) { o.MCPServer, o.OnSession = nil, onSession }},
		{name: "no signer", change: func(o *ServerOptions) { o.Signer = nil }, wantErr: "Signer"},
		{name: "no pool", change: func(o *ServerOptions) { o.Pool = nil }, wantErr: "Pool"},
		{name: "no relays", change: func(o *ServerOptions) { o.Relays = nil }, wantErr: "Relays"},
		{name: "no MCP server", change: func(o *ServerOptions) { o.MCPServer = nil }, wantErr: "MCPServer"},
		{name: "optional encryption", change: func(o *ServerOptions) { o.Encryption = core.EncryptionOptional }, wantErr: "encryption"},
		{name: "required encryption", change: func(o *ServerOptions) { o.Encryption = core.EncryptionRequired }, wantErr: "encryption"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := serverOptions(t, memrelay.New())
			tt.change(&opts)
			server, err := NewServer(opts)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				if server.opts.MaxSessions != 1000 || server.opts.IdleTimeout != 15*time.Minute {
					t.Errorf("defaults = %d sessions, %v idle, want 1000 and 15m", server.opts.MaxSessions, server.opts.IdleTimeout)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one that mentions %q", err, tt.wantErr)
			}
		})
	}
}

// Two real MCP clients use one server at the same time.
func TestServerWithTwoClients(t *testing.T) {
	tests := []struct {
		name     string
		versions [2]string // MCP version that each client asks for; empty means the newest
	}{
		{"initialize handshake", [2]string{"2025-11-25", "2025-06-18"}},
		{"server/discover", [2]string{"", ""}},
		{"one of each", [2]string{"", "2025-11-25"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, serverKey := startServer(t, serverOptions(t, pool))

				var wg sync.WaitGroup
				for i, version := range tt.versions {
					opts := testOptions(t, pool, serverKey)
					clientKey, err := opts.Signer.GetPublicKey(t.Context())
					if err != nil {
						t.Fatalf("GetPublicKey: %v", err)
					}
					transport := newTransport(t, opts)
					wg.Go(func() {
						client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
						session, err := client.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
						if err != nil {
							t.Errorf("client %d: Connect: %v", i, err)
							return
						}
						defer session.Close()

						list, err := session.ListTools(t.Context(), nil)
						if err != nil {
							t.Errorf("client %d: ListTools: %v", i, err)
							return
						}
						var tools []string
						for _, tool := range list.Tools {
							tools = append(tools, tool.Name)
						}
						if want := []string{"echo", "wait", "whoami"}; !slices.Equal(tools, want) {
							t.Errorf("client %d: tools = %v, want %v", i, tools, want)
						}
						for call := range 5 {
							message := fmt.Sprintf("message %d from client %d", call, i)
							if got := callText(t, session, "echo", map[string]any{"message": message}); got != message {
								t.Errorf("client %d: echo = %q, want %q", i, got, message)
							}
						}
						if got := callText(t, session, "whoami", nil); got != clientKey.Hex() {
							t.Errorf("client %d: the tool saw session id %q, want the client's public key", i, got)
						}
					})
				}
				wg.Wait()
				if open := server.openSessions(); open != 2 {
					t.Errorf("%d sessions are open, want one for each client", open)
				}
			})
		})
	}
}

// callText calls a tool and returns the text of its result.
func callText(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) string {
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Errorf("CallTool %s: %v", name, err)
		return ""
	}
	if result.IsError || len(result.Content) != 1 {
		t.Errorf("CallTool %s: result = %+v", name, result)
		return ""
	}
	return result.Content[0].(*mcp.TextContent).Text
}

// The server can also send notifications and requests to a client.
func TestServerSendsFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		_, serverKey := startServer(t, opts)
		changed := make(chan struct{}, 1)
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, &mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} },
		})
		session, err := client.Connect(t.Context(), newTransport(t, testOptions(t, pool, serverKey)), &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer session.Close()

		opts.MCPServer.RemoveTools("echo")
		<-changed
		for serverSession := range opts.MCPServer.Sessions() {
			if err := serverSession.Ping(t.Context(), nil); err != nil {
				t.Errorf("Ping: %v", err)
			}
		}
	})
}

func TestServerReplyTags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.Info = ServerInfo{Name: "My server", Website: "https://example.com"}
		_, server := startServer(t, opts)
		first, second := newPeer(t, pool), newPeer(t, pool)
		common := nostr.Tags{{"name", "My server"}, {"website", "https://example.com"}}

		steps := []struct {
			name   string
			client *peer
			want   nostr.Tags // after the p and e tags
		}{
			{"first reply", first, common},
			{"second reply", first, nil},
			{"first reply to another client", second, common},
		}
		for i, step := range steps {
			request := step.client.send(t, server, toolCall(i, "echo", `{"message":"hi"}`))
			reply := step.client.receiveOne(t)
			if reply.Kind != core.KindMessage || reply.PubKey != server || reply.Content != toolResult(i, "hi") {
				t.Errorf("%s: %v", step.name, reply)
			}
			want := append(nostr.Tags{{"p", step.client.pubKey.Hex()}, eTag(request)}, step.want...)
			if !reflect.DeepEqual(reply.Tags, want) {
				t.Errorf("%s: tags = %v, want %v", step.name, reply.Tags, want)
			}
		}
	})
}

// What a client gets back when it does not start with initialize, or sends it again.
func TestServerSessionStart(t *testing.T) {
	const uninitialized = `is invalid during session initialization`
	tests := []struct {
		name  string
		send  []string
		want  []string // part of each reply
		opens int      // sessions opened
	}{
		{
			name: "handshake", opens: 1,
			send: []string{initialize, initialized, toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`"name":"test-server"`, toolResult(1, "hi")},
		},
		{
			name: "no handshake", opens: 1,
			send: []string{toolCall(1, "echo", `{"message":"hi"}`), toolCall(2, "echo", `{"message":"ho"}`)},
			want: []string{toolResult(1, "hi"), toolResult(2, "ho")},
		},
		{
			name: "handshake after a stateless request", opens: 2,
			send: []string{toolCall(1, "echo", `{"message":"hi"}`), initialize, initialized, toolCall(2, "echo", `{"message":"ho"}`)},
			want: []string{toolResult(1, "hi"), `"name":"test-server"`, toolResult(2, "ho")},
		},
		{
			name: "a second handshake", opens: 2,
			send: []string{initialize, initialized, strings.Replace(initialize, `"init"`, `"again"`, 1), toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`"id":"init","result":{`, `"id":"again","result":{`, toolResult(1, "hi")},
		},
		{
			name: "no request", opens: 0,
			send: []string{initialized, `{"jsonrpc":"2.0","id":1,"result":{}}`, notification, "not JSON", `{"jsonrpc":"2.0"}`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, serverKey := startServer(t, serverOptions(t, pool))
				client := newPeer(t, pool)

				opened := make(map[*serverConn]bool)
				var got []string
				for _, content := range tt.send {
					client.send(t, serverKey, content)
					got = append(got, contents(client.receive(t))...)
					if conn := server.connection(client.pubKey); conn != nil {
						opened[conn] = true
					}
				}
				if len(got) != len(tt.want) {
					t.Fatalf("received %q, want %d replies", got, len(tt.want))
				}
				for i, want := range tt.want {
					if !strings.Contains(got[i], want) || strings.Contains(got[i], uninitialized) {
						t.Errorf("reply %d = %s, want %s", i, got[i], want)
					}
				}
				if len(opened) != tt.opens {
					t.Errorf("opened %d sessions, want %d", len(opened), tt.opens)
				}
				if open := server.openSessions(); open != min(tt.opens, 1) {
					t.Errorf("%d sessions are open at the end", open)
				}
			})
		})
	}
}

func TestNeedsState(t *testing.T) {
	tests := []struct {
		name    string
		request string
		want    bool
	}{
		{"initialize", initialize, false},
		{"MCP 2026-07-28", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, false},
		{"no params", request, true},
		{"no protocol version", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"progressToken":1}}}`, true},
		{"params is a list", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":[1]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := needsState(decode(t, tt.request)); got != tt.want {
				t.Errorf("needsState = %v, want %v", got, tt.want)
			}
		})
	}
}

// Two programs can use the same key at the same time.
func TestServerSharedKey(t *testing.T) {
	tests := []struct {
		name   string
		second string // sent while the first request is running
		want   string // its reply
	}{
		{"same request id", toolCall(1, "echo", `{"message":"hi"}`), toolResult(1, "hi")},
		{"new handshake", initialize, `"name":"test-server"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, serverKey := startServer(t, serverOptions(t, pool))
				client := newPeer(t, pool)

				slow := client.send(t, serverKey, toolCall(1, "wait", `{"seconds":10}`))
				quick := client.send(t, serverKey, tt.second)
				if reply := client.receiveOne(t); !strings.Contains(reply.Content, tt.want) || !reflect.DeepEqual(reply.Tags[1], nostr.Tag(eTag(quick))) {
					t.Errorf("second program received %v", reply)
				}
				time.Sleep(9 * time.Second)
				if reply := client.receiveOne(t); reply.Content != toolResult(1, "done") || !reflect.DeepEqual(reply.Tags[1], nostr.Tag(eTag(slow))) {
					t.Errorf("first program received %v", reply)
				}
				if open := server.openSessions(); open != 1 {
					t.Errorf("%d sessions are open, want 1", open)
				}
			})
		})
	}
}

func TestServerCancelledRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server, serverKey := startServer(t, serverOptions(t, pool))
		client := newPeer(t, pool)

		client.send(t, serverKey, toolCall(1, "wait", `{"seconds":3600}`))
		client.send(t, serverKey, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
		if got := client.receive(t); len(got) != 0 {
			t.Errorf("received %q for a cancelled request", contents(got))
		}
		if server.connection(client.pubKey).busy() {
			t.Error("the cancelled request still counts as open")
		}
		client.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`))
		if reply := client.receiveOne(t); reply.Content != toolResult(1, "hi") {
			t.Errorf("received %q after the cancellation", reply.Content)
		}
	})
}

func TestServerAllowed(t *testing.T) {
	call := toolCall(1, "echo", `{"message":"hi"}`)
	tests := []struct {
		name      string
		everyone  bool // no allowlist
		listed    bool // the client is on the allowlist
		announced bool
		send      string
		want      []string
	}{
		{name: "everyone is allowed", everyone: true, send: call, want: []string{toolResult(1, "hi")}},
		{name: "allowed", listed: true, send: call, want: []string{toolResult(1, "hi")}},
		{name: "allowed on an announced server", listed: true, announced: true, send: call, want: []string{toolResult(1, "hi")}},
		{name: "not allowed", send: call},
		{name: "not allowed on an announced server", announced: true, send: call, want: []string{refused(1, "Unauthorized")}},
		{name: "notification", announced: true, send: notification},
		{name: "response", announced: true, send: response},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				client := newPeer(t, pool)
				opts := serverOptions(t, pool)
				opts.Announced = tt.announced
				if !tt.everyone {
					opts.Allowed = []nostr.PubKey{nostr.Generate().Public()}
				}
				if tt.listed {
					opts.Allowed = append(opts.Allowed, client.pubKey)
				}
				server, serverKey := startServer(t, opts)

				request := client.send(t, serverKey, tt.send)
				replies := client.receive(t)
				if got := contents(replies); !slices.Equal(got, tt.want) {
					t.Fatalf("received %q, want %q", got, tt.want)
				}
				for _, reply := range replies {
					if want := (nostr.Tags{{"p", client.pubKey.Hex()}, eTag(request)}); !reflect.DeepEqual(reply.Tags, want) {
						t.Errorf("tags = %v, want %v", reply.Tags, want)
					}
				}
				if open := server.openSessions(); open > 0 && !tt.everyone && !tt.listed {
					t.Error("a client that is not allowed has a session")
				}
			})
		})
	}
}

func TestServerMaxSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.MaxSessions = 2
		server, serverKey := startServer(t, opts)
		a, b, c := newPeer(t, pool), newPeer(t, pool), newPeer(t, pool)
		call := func(client *peer, id int) {
			t.Helper()
			client.send(t, serverKey, toolCall(id, "echo", `{"message":"hi"}`))
			if got := client.receiveOne(t).Content; got != toolResult(id, "hi") {
				t.Errorf("received %q", got)
			}
		}

		steps := []struct {
			client *peer
			open   []*peer // afterwards
		}{
			{a, []*peer{a}},
			{b, []*peer{a, b}},
			{a, []*peer{a, b}},
			{c, []*peer{a, c}}, // b was unused for longest
			{b, []*peer{b, c}}, // b can come back
		}
		for i, step := range steps {
			call(step.client, i)
			for name, client := range map[string]*peer{"a": a, "b": b, "c": c} {
				if open := server.connection(client.pubKey) != nil; open != slices.Contains(step.open, client) {
					t.Errorf("step %d: client %s has a session: %v", i, name, open)
				}
			}
		}

		// A new handshake replaces the client's own session and evicts nobody.
		b.send(t, serverKey, initialize)
		b.receiveOne(t)
		if server.connection(c.pubKey) == nil {
			t.Error("replacing a session evicted another client")
		}
	})
}

func TestServerIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.IdleTimeout = time.Minute
		server, serverKey := startServer(t, opts)
		client := newPeer(t, pool)
		isOpen := func() bool { return server.connection(client.pubKey) != nil }

		client.send(t, serverKey, toolCall(1, "wait", `{"seconds":600}`))
		time.Sleep(599 * time.Second)
		if !isOpen() {
			t.Fatal("the session closed during a tool call")
		}
		time.Sleep(time.Second)
		if got := client.receiveOne(t).Content; got != toolResult(1, "done") {
			t.Errorf("received %q", got)
		}
		time.Sleep(50 * time.Second)
		if !isOpen() {
			t.Error("the session closed too early")
		}
		time.Sleep(30 * time.Second)
		if isOpen() {
			t.Error("the idle session is still open")
		}

		client.send(t, serverKey, toolCall(2, "echo", `{"message":"back"}`))
		if got := client.receiveOne(t).Content; got != toolResult(2, "back") {
			t.Errorf("received %q after the session closed", got)
		}
	})
}

func TestServerOnSession(t *testing.T) {
	type call struct {
		client    nostr.PubKey
		stateless bool
	}
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		var mu sync.Mutex
		var calls []call
		opts := serverOptions(t, pool)
		opts.MCPServer = nil
		opts.OnSession = func(ctx context.Context, client nostr.PubKey, transport mcp.Transport, stateless bool) error {
			mu.Lock()
			calls = append(calls, call{client, stateless})
			mu.Unlock()
			conn, err := transport.Connect(ctx)
			if err != nil {
				return err
			}
			if _, err := transport.Connect(ctx); err == nil {
				t.Error("a session's transport connected twice")
			}
			for {
				msg, err := conn.Read(ctx)
				if err != nil {
					if !errors.Is(err, mcp.ErrConnectionClosed) {
						t.Errorf("Read: %v", err)
					}
					return nil
				}
				if core.Method(msg) == "fail" {
					return errors.New("the session failed")
				}
				if core.IsRequest(msg) {
					if err := conn.Write(ctx, &jsonrpc.Response{ID: core.RequestID(msg), Result: []byte(`{}`)}); err != nil {
						t.Errorf("Write: %v", err)
					}
				}
			}
		}
		server, serverKey := startServer(t, opts)
		stateful, stateless := newPeer(t, pool), newPeer(t, pool)

		for _, content := range []string{initialize, initialized, request} {
			stateful.send(t, serverKey, content)
			stateful.receive(t)
		}
		stateless.send(t, serverKey, request)
		if got := stateless.receiveOne(t).Content; got != `{"jsonrpc":"2.0","id":1,"result":{}}` {
			t.Errorf("received %q", got)
		}
		stateless.send(t, serverKey, `{"jsonrpc":"2.0","method":"fail"}`)
		stateless.receive(t)
		if server.connection(stateless.pubKey) != nil {
			t.Error("the connection is still open after OnSession returned an error")
		}
		stateless.send(t, serverKey, request)
		stateless.receiveOne(t)

		mu.Lock()
		defer mu.Unlock()
		want := []call{{stateful.pubKey, false}, {stateless.pubKey, true}, {stateless.pubKey, true}}
		if !slices.Equal(calls, want) {
			t.Errorf("OnSession calls = %v, want %v", calls, want)
		}
	})
}

// A client whose session does not read must not hold up the others.
func TestServerFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		slow, other := newPeer(t, pool), newPeer(t, pool)
		opts := serverOptions(t, pool)
		mcpServer := opts.MCPServer
		opts.OnSession = func(ctx context.Context, client nostr.PubKey, transport mcp.Transport, _ bool) error {
			if client == slow.pubKey {
				<-ctx.Done()
				return nil
			}
			_, err := mcpServer.Connect(ctx, transport, &mcp.ServerSessionOptions{State: statelessState()})
			return err
		}
		server, serverKey := startServer(t, opts)

		for i := range inboundBuffer + 1 {
			slow.send(t, serverKey, toolCall(i, "echo", `{"message":"hi"}`))
		}
		if got := slow.receiveOne(t).Content; got != refused(inboundBuffer, "Server busy") {
			t.Errorf("received %q, want the last request refused", got)
		}
		// This response is dropped too. Request 1 only has the same id, so it must stay open.
		slow.send(t, serverKey, response)
		slow.receive(t)
		if _, ok := server.connection(slow.pubKey).request(core.RequestID(decode(t, response))); !ok {
			t.Error("a dropped response made the server forget a request with the same id")
		}
		other.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`))
		if got := other.receiveOne(t).Content; got != toolResult(1, "hi") {
			t.Errorf("the other client received %q", got)
		}
	})
}

func TestServerIgnoresEvents(t *testing.T) {
	tests := []struct {
		name   string
		events func(valid nostr.Event) []nostr.Event // what the server receives
		want   []string
	}{
		{
			name:   "duplicate",
			events: func(valid nostr.Event) []nostr.Event { return []nostr.Event{valid, valid} },
			want:   []string{toolResult(1, "hi")},
		},
		{
			name: "wrong signature",
			events: func(valid nostr.Event) []nostr.Event {
				valid.Sig = [64]byte{1}
				return []nostr.Event{valid}
			},
		},
		{
			name: "wrong id",
			events: func(valid nostr.Event) []nostr.Event {
				valid.ID = nostr.ID{1}
				return []nostr.Event{valid}
			},
		},
		{
			name: "changed content, then the real event with the same id",
			events: func(valid nostr.Event) []nostr.Event {
				changed := valid
				changed.Content = toolCall(1, "echo", `{"message":"changed"}`)
				return []nostr.Event{changed, valid}
			},
			want: []string{toolResult(1, "hi")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := newPeer(t, memrelay.New())
				pool := feedPool{Pool: client.pool, feed: make(chan nostr.Event)}
				_, serverKey := startServer(t, serverOptions(t, pool))
				valid := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "echo", `{"message":"hi"}`))
				for _, evt := range tt.events(valid) {
					pool.feed <- evt
					time.Sleep(2 * time.Second) // two answers in the same second would be the same event
				}
				if got := contents(client.receive(t)); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestServerIgnoresGiftWraps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey := startServer(t, serverOptions(t, pool))
		client := newPeer(t, pool)
		for _, kind := range []int{core.KindGiftWrap, core.KindEphemeralGiftWrap} {
			wrap := client.event(t, nostr.Event{PubKey: serverKey}, kind, toolCall(1, "echo", `{"message":"hi"}`))
			if err := pool.Publish(t.Context(), testURLs, wrap); err != nil {
				t.Fatalf("Publish: %v", err)
			}
		}
		if got := client.receive(t); len(got) != 0 {
			t.Errorf("received %q", contents(got))
		}
	})
}

// A reply that no relay accepts is lost, but the session goes on.
func TestServerFailedPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		client := newPeer(t, relays)
		pool := &flakyPool{Pool: relays, down: true}
		opts := serverOptions(t, pool)
		opts.Info.Name = "My server"
		var logs strings.Builder
		opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		server, serverKey := startServer(t, opts)

		client.send(t, serverKey, toolCall(1, "echo", `{"message":"lost"}`))
		if got := client.receive(t); len(got) != 0 {
			t.Fatalf("received %q from a relay that is down", contents(got))
		}
		conn := server.connection(client.pubKey)
		synctest.Wait() // until nothing uses the pool and the logs
		pool.down = false
		if !strings.Contains(logs.String(), "could not send a message") {
			t.Errorf("the lost reply was not logged: %s", logs.String())
		}
		client.send(t, serverKey, toolCall(2, "echo", `{"message":"hi"}`))
		reply := client.receiveOne(t)
		if reply.Content != toolResult(2, "hi") {
			t.Errorf("received %q", reply.Content)
		}
		if core.FirstTagValue(asStrings(reply.Tags), "name") != "My server" {
			t.Errorf("tags = %v, want the common tags that the lost reply had", reply.Tags)
		}
		if server.connection(client.pubKey) != conn {
			t.Error("the failed reply ended the session")
		}
	})
}

func asStrings(tags nostr.Tags) [][]string {
	var got [][]string
	for _, tag := range tags {
		got = append(got, tag)
	}
	return got
}

func TestServerRunEnds(t *testing.T) {
	tests := []struct {
		name    string
		end     func(cancel context.CancelFunc, pool relay.Pool)
		wantErr string // empty if Run returns nil
	}{
		{"context cancelled", func(cancel context.CancelFunc, _ relay.Pool) { cancel() }, ""},
		{"pool closed", func(_ context.CancelFunc, pool relay.Pool) { pool.Close() }, "subscription ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, err := NewServer(serverOptions(t, pool))
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				serverKey, err := server.opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- server.Run(ctx) }()
				synctest.Wait()

				// One client is idle and one is waiting for a tool.
				for i, arguments := range []string{`{"seconds":0}`, `{"seconds":3600}`} {
					newPeer(t, pool).send(t, serverKey, toolCall(i, "wait", arguments))
				}
				synctest.Wait()
				if open := server.openSessions(); open != 2 {
					t.Fatalf("%d sessions are open, want 2", open)
				}

				start := time.Now()
				tt.end(cancel, pool)
				err = <-done
				if waited := time.Since(start); waited != 0 {
					t.Errorf("Run returned after %v, want at once", waited)
				}
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("Run error = %v, want %q", err, tt.wantErr)
				}
				if open := server.openSessions(); open != 0 {
					t.Errorf("%d sessions are still open", open)
				}
				if err := server.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "once") {
					t.Errorf("second Run error = %v", err)
				}
			})
		})
	}
}
