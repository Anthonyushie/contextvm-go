package transport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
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
)

const (
	initialize  = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
	initialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}`

	// What a client of MCP 2026-07-28 starts with.
	discover = `{"jsonrpc":"2.0","id":"discover","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
)

// listTools returns a tools/list request that names an MCP version in _meta.
func listTools(version string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":"list","method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":%q,"io.modelcontextprotocol/clientCapabilities":{}}}}`, version)
}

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
func (p *peer) send(t *testing.T, server nostr.PubKey, content string, tags ...[]string) nostr.Event {
	t.Helper()
	evt := p.event(t, nostr.Event{PubKey: server}, core.KindMessage, content, tags...)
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
		opts.Info = ServerInfo{Name: "My server", About: "It echoes"}
		_, server := startServer(t, opts)
		first, second := newPeer(t, pool), newPeer(t, pool)
		common := nostr.Tags{{"name", "My server"}, {"about", "It echoes"}}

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

		// Of two first replies at the same time, only one has the common tags.
		third := newPeer(t, pool)
		for i := range 2 {
			third.send(t, server, toolCall(i, "wait", `{"seconds":0}`))
		}
		var named int
		replies := third.receive(t)
		for _, reply := range replies {
			if reply.Tags.Find("name") != nil {
				named++
			}
		}
		if len(replies) != 2 || named != 1 {
			t.Errorf("%d of %d replies have a name tag, want 1 of 2", named, len(replies))
		}
	})
}

// Two clients use the JSON-RPC id 1 at the same moment.
func TestServerSameIDFromTwoClients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)

		// The meet tool returns once both clients have called it, so both requests are open together.
		type input struct {
			Message string `json:"message"`
		}
		var arrived sync.WaitGroup
		arrived.Add(2)
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "meet"}, func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
			arrived.Done()
			arrived.Wait()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Message}}}, nil, nil
		})
		_, serverKey := startServer(t, opts)

		// Every message from the server, whoever it is for.
		published, err := pool.Subscribe(t.Context(), testURLs, nostr.Filter{
			Kinds:   []nostr.Kind{core.KindMessage},
			Authors: []nostr.PubKey{serverKey},
		})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}

		clients := []*peer{newPeer(t, pool), newPeer(t, pool)}
		want := make(map[string]nostr.Tags) // by content
		var requests []nostr.Event
		for i, client := range clients {
			message := fmt.Sprintf("for client %d", i)
			request := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "meet", fmt.Sprintf(`{"message":%q}`, message)))
			requests = append(requests, request)
			want[toolResult(1, message)] = nostr.Tags{{"p", client.pubKey.Hex()}, eTag(request)}
		}
		var wg sync.WaitGroup
		for _, request := range requests {
			wg.Go(func() {
				if err := pool.Publish(t.Context(), testURLs, request); err != nil {
					t.Errorf("Publish: %v", err)
				}
			})
		}
		wg.Wait()

		for range clients {
			evt := <-published
			if evt.Kind != core.KindMessage || !evt.CheckID() || !evt.VerifySignature() {
				t.Errorf("published an invalid event: %v", evt)
			}
			if !reflect.DeepEqual(evt.Tags, want[evt.Content]) {
				t.Errorf("%s has tags %v, want %v", evt.Content, evt.Tags, want[evt.Content])
			}
			delete(want, evt.Content)
		}
		for i, client := range clients {
			if got := client.receiveOne(t).Content; got != toolResult(1, fmt.Sprintf("for client %d", i)) {
				t.Errorf("client %d received %q", i, got)
			}
		}
		select {
		case evt := <-published:
			t.Errorf("published one event too many: %v", evt)
		default:
		}
	})
}

// openConn starts a server that leaves its connections to the test. It returns
// the server, its public key and a channel with the connection of each new client.
func openConn(t *testing.T, pool relay.Pool) (*Server, nostr.PubKey, <-chan mcp.Connection) {
	t.Helper()
	return openConnWith(t, serverOptions(t, pool))
}

func openConnWith(t *testing.T, opts ServerOptions) (*Server, nostr.PubKey, <-chan mcp.Connection) {
	t.Helper()
	conns := make(chan mcp.Connection, 10)
	opts.OnSession = func(ctx context.Context, _ nostr.PubKey, transport mcp.Transport, _ bool) error {
		conn, err := transport.Connect(ctx)
		conns <- conn
		return err
	}
	server, serverKey := startServer(t, opts)
	return server, serverKey, conns
}

// The tags of every kind of message that a server can write.
func TestServerWriteTags(t *testing.T) {
	progress := func(token string) string {
		return `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":` + token + `,"progress":1}}`
	}
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)

		// The open requests: number i has the id i and this progress token.
		requests := make(map[int]nostr.Event)
		for i, token := range []string{`"text"`, `7`, `"same"`, `"same"`, `null`} {
			requests[i] = client.send(t, serverKey, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"_meta":{"progressToken":%s}}}`, i, token))
		}
		conn := <-conns

		const none = -1 // no e tag
		steps := []struct {
			name    string
			content string
			answers int // the request that the e tag names
			wantErr bool
		}{
			{name: "progress with a string token", content: progress(`"text"`), answers: 0},
			{name: "progress with a number token", content: progress(`7`), answers: 1},
			{name: "progress with the number as a string", content: progress(`"7"`), answers: none},
			{name: "progress with a token of two requests", content: progress(`"same"`), answers: 3},
			{name: "progress with an unknown token", content: progress(`"other"`), answers: none},
			{name: "progress with a null token", content: progress(`null`), answers: none},
			{name: "progress with an invalid token", content: progress(`{"an":"object"}`), answers: none},
			{name: "another notification", content: `{"jsonrpc":"2.0","method":"notifications/message","params":{"progressToken":7}}`, answers: none},
			{name: "request", content: `{"jsonrpc":"2.0","id":1,"method":"ping"}`, answers: none},
			{name: "response", content: `{"jsonrpc":"2.0","id":0,"result":{}}`, answers: 0},
			{name: "error response", content: `{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"failed"}}`, answers: 4},
			{name: "second response", content: `{"jsonrpc":"2.0","id":0,"result":{}}`, wantErr: true},
			{name: "response to nothing", content: `{"jsonrpc":"2.0","id":"nothing","result":{}}`, wantErr: true},
			{name: "progress after the response", content: progress(`"text"`), answers: none},
			{name: "response to the newer request with the token", content: `{"jsonrpc":"2.0","id":3,"result":{}}`, answers: 3},
			{name: "progress of the older request with the token", content: progress(`"same"`), answers: 2},
		}
		for _, step := range steps {
			err := conn.Write(t.Context(), decode(t, step.content))
			if step.wantErr {
				if !errors.Is(err, errRejected) {
					t.Errorf("%s: Write error = %v, want errRejected", step.name, err)
				}
				if got := client.receive(t); len(got) != 0 {
					t.Errorf("%s: published %v", step.name, got)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: Write: %v", step.name, err)
				continue
			}
			want := nostr.Tags{{"p", client.pubKey.Hex()}}
			if step.answers != none {
				want = append(want, eTag(requests[step.answers]))
			}
			got := client.receiveOne(t)
			if got.Content != step.content || !reflect.DeepEqual(got.Tags, want) {
				t.Errorf("%s: published %s with tags %v, want tags %v", step.name, got.Content, got.Tags, want)
			}
		}
	})
}

// What reaches Read after the server has sent a request with the id 7.
func TestServerReceivesResponses(t *testing.T) {
	const answer = `{"jsonrpc":"2.0","id":7,"result":{"roots":[]}}`
	tests := []struct {
		name  string
		reply func(t *testing.T, client, stranger *peer, server nostr.PubKey, question nostr.Event)
		want  []string
	}{
		{
			name: "response with the right e tag",
			reply: func(t *testing.T, client, _ *peer, server nostr.PubKey, question nostr.Event) {
				client.send(t, server, answer, eTag(question))
			},
			want: []string{answer},
		},
		{
			name: "response with another JSON-RPC id",
			reply: func(t *testing.T, client, _ *peer, server nostr.PubKey, question nostr.Event) {
				client.send(t, server, strings.Replace(answer, "7", "8", 1), eTag(question))
			},
			want: []string{answer},
		},
		{
			name: "second response",
			reply: func(t *testing.T, client, _ *peer, server nostr.PubKey, question nostr.Event) {
				client.send(t, server, answer, eTag(question))
				client.send(t, server, errorResponse, eTag(question))
			},
			want: []string{answer},
		},
		{
			name: "response without the right e tag",
			reply: func(t *testing.T, client, _ *peer, server nostr.PubKey, _ nostr.Event) {
				client.send(t, server, answer)
				client.send(t, server, answer, []string{"e", nostr.ID{7}.Hex()})
			},
		},
		{
			name: "response from another client",
			reply: func(t *testing.T, _, stranger *peer, server nostr.PubKey, question nostr.Event) {
				stranger.send(t, server, answer, eTag(question))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				_, serverKey, conns := openConn(t, pool)
				client, stranger := newPeer(t, pool), newPeer(t, pool)
				client.send(t, serverKey, request)
				stranger.send(t, serverKey, request)
				conn, other := <-conns, <-conns
				if conn.SessionID() != client.pubKey.Hex() {
					conn, other = other, conn
				}
				readAll(t, conn) // the requests that opened the connections
				readAll(t, other)

				write(t, conn, serverRequest)
				tt.reply(t, client, stranger, serverKey, client.receiveOne(t))
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
				if got := readAll(t, other); len(got) != 0 {
					t.Errorf("the other connection received %q", got)
				}
			})
		})
	}
}

// A replaced connection still gets the answers to its own requests, although the
// new connection uses the same ids.
func TestServerResponseAfterReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)

		var questions []nostr.Event
		var open []mcp.Connection
		for range 2 {
			client.send(t, serverKey, initialize)
			conn := <-conns
			readAll(t, conn)
			write(t, conn, serverRequest)
			questions = append(questions, client.receiveOne(t))
			open = append(open, conn)
		}
		for i, conn := range open {
			answer := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"result":{"connection":%d}}`, i)
			client.send(t, serverKey, answer, eTag(questions[i]))
			if got := readAll(t, conn); !slices.Equal(got, []string{answer}) {
				t.Errorf("connection %d received %q, want %q", i, got, answer)
			}
		}
	})
}

// A response ends the wait for a relay that never confirms the request.
func TestServerRequestWithoutConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, unconfirmedPool{pool})
		client := newPeer(t, pool)
		client.send(t, serverKey, request)
		conn := <-conns
		readAll(t, conn)

		start := time.Now()
		written := make(chan error, 1)
		go func() { written <- conn.Write(t.Context(), decode(t, serverRequest)) }()
		client.send(t, serverKey, `{"jsonrpc":"2.0","id":7,"result":{}}`, eTag(client.receiveOne(t)))
		if err := <-written; err != nil {
			t.Errorf("Write: %v", err)
		}
		if waited := time.Since(start); waited > 2*time.Second {
			t.Errorf("Write returned after %v, want as soon as the response arrived", waited)
		}

		// Without a response, Write gives up after 30 s and expects none any more.
		start = time.Now()
		if err := conn.Write(t.Context(), decode(t, `{"jsonrpc":"2.0","id":8,"method":"ping"}`)); !errors.Is(err, errRejected) {
			t.Errorf("Write error = %v, want errRejected", err)
		}
		if waited := time.Since(start); waited != 30*time.Second {
			t.Errorf("Write gave up after %v, want 30s", waited)
		}
		if left := len(conn.(*serverConn).pending); left != 0 {
			t.Errorf("%d requests still wait for a response", left)
		}
	})
}

// Two real clients use the same progress token at the same time.
func TestServerProgress(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				type input struct {
					Message string `json:"message"`
				}
				mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "steps"}, func(ctx context.Context, req *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
					for step := range 3 {
						time.Sleep(time.Second)
						err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
							ProgressToken: req.Params.GetProgressToken(),
							Message:       in.Message,
							Progress:      float64(step),
						})
						if err != nil {
							return nil, nil, err
						}
					}
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Message}}}, nil, nil
				})
				_, serverKey := startServer(t, opts)

				var wg sync.WaitGroup
				for _, name := range []string{"first", "second"} {
					transport := newTransport(t, testOptions(t, pool, serverKey))
					wg.Go(func() {
						got := make(chan string, 10)
						client := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1.0.0"}, &mcp.ClientOptions{
							ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
								got <- fmt.Sprintf("%v %s %v", req.Params.ProgressToken, req.Params.Message, req.Params.Progress)
							},
						})
						session, err := client.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
						if err != nil {
							t.Errorf("Connect: %v", err)
							return
						}
						defer session.Close()
						params := &mcp.CallToolParams{Name: "steps", Arguments: map[string]any{"message": name}}
						params.SetProgressToken("token")
						if _, err := session.CallTool(t.Context(), params); err != nil {
							t.Errorf("CallTool: %v", err)
						}
						for step := range 3 {
							if want := fmt.Sprintf("token %s %d", name, step); <-got != want {
								t.Errorf("client %s did not receive %q", name, want)
							}
						}
						if len(got) != 0 {
							t.Errorf("client %s received too much progress", name)
						}
					})
				}
				wg.Wait()
			})
		})
	}
}

// A tool asks a real client for everything that a server can ask for.
func TestServerAsksClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "ask"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			if err := req.Session.Ping(ctx, nil); err != nil {
				return nil, nil, fmt.Errorf("ping: %w", err)
			}
			roots, err := req.Session.ListRoots(ctx, nil)
			if err != nil {
				return nil, nil, fmt.Errorf("roots: %w", err)
			}
			elicited, err := req.Session.Elicit(ctx, &mcp.ElicitParams{Message: "Continue?"})
			if err != nil {
				return nil, nil, fmt.Errorf("elicitation: %w", err)
			}
			sampled, err := req.Session.CreateMessage(ctx, &mcp.CreateMessageParams{MaxTokens: 10})
			if err != nil {
				return nil, nil, fmt.Errorf("sampling: %w", err)
			}
			text := fmt.Sprint(roots.Roots[0].URI, " ", elicited.Action, " ", sampled.Model)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		})
		_, serverKey := startServer(t, opts)

		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, &mcp.ClientOptions{
			ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{Action: "accept"}, nil
			},
			CreateMessageHandler: func(context.Context, *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
				return &mcp.CreateMessageResult{Model: "test-model", Role: "assistant", Content: &mcp.TextContent{Text: "hi"}}, nil
			},
		})
		client.AddRoots(&mcp.Root{URI: "file:///project"})
		session, err := client.Connect(t.Context(), newTransport(t, testOptions(t, pool, serverKey)), &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer session.Close()
		if got, want := callText(t, session, "ask", nil), "file:///project accept test-model"; got != want {
			t.Errorf("the tool returned %q, want %q", got, want)
		}
	})
}

// A cancellation from the MCP side only drops the request that it names.
func TestServerCancelsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)
		client.send(t, serverKey, request)
		conn := <-conns
		readAll(t, conn)

		var questions []nostr.Event
		for _, id := range []int{7, 8} {
			write(t, conn, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, id))
			questions = append(questions, client.receiveOne(t))
		}
		write(t, conn, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
		if got, want := client.receiveOne(t).Tags, (nostr.Tags{{"p", client.pubKey.Hex()}}); !reflect.DeepEqual(got, want) {
			t.Errorf("the cancellation has tags %v, want %v", got, want)
		}
		for _, question := range questions {
			client.send(t, serverKey, `{"jsonrpc":"2.0","id":0,"result":{}}`, eTag(question))
		}
		if got, want := readAll(t, conn), []string{`{"jsonrpc":"2.0","id":8,"result":{}}`}; !slices.Equal(got, want) {
			t.Errorf("received %q, want %q", got, want)
		}
	})
}

// When a tool stops waiting for the client, a late response is dropped.
func TestServerStopsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "ping"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return nil, nil, req.Session.Ping(ctx, nil)
		})
		server, serverKey := startServer(t, opts)
		client := newPeer(t, pool)

		client.send(t, serverKey, toolCall(1, "ping", `{}`))
		ping := client.receiveOne(t)
		time.Sleep(5 * time.Second)
		if got := contents(client.receive(t)); len(got) != 2 { // the cancellation and the tool's error, in any order
			t.Errorf("received %q", got)
		}
		conn := server.connection(client.pubKey)
		if left := len(conn.pending); left != 0 {
			t.Errorf("%d requests still wait for a response", left)
		}
		client.send(t, serverKey, `{"jsonrpc":"2.0","id":1,"result":{}}`, eTag(ping))
		client.send(t, serverKey, toolCall(2, "echo", `{"message":"hi"}`))
		if got := client.receiveOne(t).Content; got != toolResult(2, "hi") {
			t.Errorf("received %q", got)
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
			name: "ping before anything else", opens: 1,
			send: []string{`{"jsonrpc":"2.0","id":0,"method":"ping"}`, toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`{"jsonrpc":"2.0","id":0,"result":{}}`, toolResult(1, "hi")},
		},
		{
			name: "no handshake, with a legacy version in _meta", opens: 1,
			send: []string{listTools("2025-11-25"), toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`"name":"echo"`, toolResult(1, "hi")},
		},
		{
			name: "MCP 2026-07-28 without server/discover", opens: 1,
			send: []string{listTools("2026-07-28"), toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`"resultType":"complete"`, toolResult(1, "hi")},
		},
		{
			name: "server/discover, then a legacy client with the same key", opens: 2,
			send: []string{discover, toolCall(1, "echo", `{"message":"hi"}`), initialize, initialized, toolCall(2, "echo", `{"message":"ho"}`)},
			want: []string{`"supportedVersions":["2026-07-28"`, toolResult(1, "hi"), `"name":"test-server"`, toolResult(2, "ho")},
		},
		{
			name: "server/discover without a version, then a handshake", opens: 2,
			send: []string{`{"jsonrpc":"2.0","id":0,"method":"server/discover"}`, initialize, initialized, toolCall(1, "echo", `{"message":"hi"}`)},
			want: []string{`"code":-32601`, `"name":"test-server"`, toolResult(1, "hi")},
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
		{"server/discover", discover, false},
		{"server/discover without a version", `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`, false},
		{"MCP 2026-07-28", listTools("2026-07-28"), false},
		{"later MCP version", listTools("2027-01-01"), false},
		{"MCP 2025-11-25 in _meta", listTools("2025-11-25"), true},
		{"empty protocol version", listTools(""), true},
		{"protocol version is a number", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":20260728}}}`, true},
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

// What a tool sees of a client that skipped the handshake.
func TestServerStatelessClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "client"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			if _, err := req.Session.Elicit(ctx, &mcp.ElicitParams{Message: "Continue?"}); err == nil {
				t.Error("Elicit reached a client that did not say that it supports it")
			}
			text := req.ClientInfo().Name + " " + req.ProtocolVersion()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		})
		_, serverKey := startServer(t, opts)
		client := newPeer(t, pool)
		client.send(t, serverKey, toolCall(1, "client", `{}`))
		if got, want := client.receiveOne(t).Content, toolResult(1, "contextvm-stateless-client 2025-11-25"); got != want {
			t.Errorf("received %q, want %q", got, want)
		}
	})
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
		opts.Info.Name = "My server"
		server, serverKey := startServer(t, opts)
		a, b, c := newPeer(t, pool), newPeer(t, pool), newPeer(t, pool)

		steps := []struct {
			client  *peer
			open    []*peer // afterwards
			evicted *peer   // by this step
			isNew   bool    // the client gets a new session, so its reply has the common tags
		}{
			{client: a, open: []*peer{a}, isNew: true},
			{client: b, open: []*peer{a, b}, isNew: true},
			{client: a, open: []*peer{a, b}},
			{client: c, open: []*peer{a, c}, evicted: b, isNew: true}, // b was unused for longest
			{client: b, open: []*peer{b, c}, evicted: a, isNew: true}, // b comes back
		}
		for i, step := range steps {
			var evicted *serverConn
			if step.evicted != nil {
				evicted = server.connection(step.evicted.pubKey)
			}
			step.client.send(t, serverKey, toolCall(i, "echo", `{"message":"hi"}`))
			reply := step.client.receiveOne(t)
			if reply.Content != toolResult(i, "hi") {
				t.Errorf("step %d: received %q", i, reply.Content)
			}
			if isNew := reply.Tags.Find("name") != nil; isNew != step.isNew {
				t.Errorf("step %d: the reply has the common tags: %v, want %v", i, isNew, step.isNew)
			}
			for name, client := range map[string]*peer{"a": a, "b": b, "c": c} {
				if open := server.connection(client.pubKey) != nil; open != slices.Contains(step.open, client) {
					t.Errorf("step %d: client %s has a session: %v", i, name, open)
				}
			}
			if evicted != nil && !evicted.closed() {
				t.Errorf("step %d: the evicted connection is still open", i)
			}
			var mcpSessions int
			for range opts.MCPServer.Sessions() {
				mcpSessions++
			}
			if open := server.openSessions(); open != len(step.open) || mcpSessions != len(step.open) {
				t.Errorf("step %d: %d connections and %d MCP sessions, want %d", i, open, mcpSessions, len(step.open))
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

// Three real clients share two sessions, so nearly every call evicts another
// client. They notice nothing, although they do the handshake only once.
func TestServerMaxSessionsWithRealClients(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.MaxSessions = 2
				server, serverKey := startServer(t, opts)

				var sessions []*mcp.ClientSession
				for range 3 {
					client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
					session, err := client.Connect(t.Context(), newTransport(t, testOptions(t, pool, serverKey)), &mcp.ClientSessionOptions{ProtocolVersion: version})
					if err != nil {
						t.Fatalf("Connect: %v", err)
					}
					defer session.Close()
					sessions = append(sessions, session)
				}
				for round := range 3 {
					for i, session := range sessions {
						message := fmt.Sprintf("round %d, client %d", round, i)
						if got := callText(t, session, "echo", map[string]any{"message": message}); got != message {
							t.Errorf("echo = %q, want %q", got, message)
						}
						if open := server.openSessions(); open != 2 {
							t.Errorf("%d sessions are open, want 2", open)
						}
					}
				}
			})
		})
	}
}

// A closed session is forgotten at once, even while its tool ignores that it has
// to stop. Otherwise it would keep a place that another client could have.
func TestServerForgetsBusySession(t *testing.T) {
	tests := []struct {
		name  string
		close func(t *testing.T, server nostr.PubKey, busy, other *peer)
		open  int // sessions left
	}{
		{
			name: "evicted by another client", open: 1,
			close: func(t *testing.T, server nostr.PubKey, _, other *peer) {
				other.send(t, server, toolCall(1, "echo", `{"message":"hi"}`))
				if got := other.receiveOne(t).Content; got != toolResult(1, "hi") {
					t.Errorf("received %q", got)
				}
			},
		},
		{
			name: "idle after the client cancelled its request", open: 0,
			close: func(t *testing.T, server nostr.PubKey, busy, _ *peer) {
				busy.send(t, server, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
				time.Sleep(15 * time.Second)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.MaxSessions = 1
				opts.IdleTimeout = 10 * time.Second
				var returned atomic.Bool
				mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "stubborn"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
					<-ctx.Done()
					time.Sleep(time.Minute)
					returned.Store(true)
					return nil, nil, nil
				})
				server, serverKey := startServer(t, opts)
				busy, other := newPeer(t, pool), newPeer(t, pool)
				busy.send(t, serverKey, toolCall(1, "stubborn", `{}`))
				synctest.Wait()
				conn := server.connection(busy.pubKey)

				tt.close(t, serverKey, busy, other)
				synctest.Wait()
				if open := server.openSessions(); open != tt.open || returned.Load() {
					t.Errorf("%d sessions are open, want %d; the tool returned: %v, want false", open, tt.open, returned.Load())
				}
				if _, err := conn.Read(t.Context()); !errors.Is(err, mcp.ErrConnectionClosed) {
					t.Errorf("Read error = %v, want ErrConnectionClosed", err)
				}
				if err := conn.Write(t.Context(), decode(t, notification)); !errors.Is(err, mcp.ErrConnectionClosed) {
					t.Errorf("Write error = %v, want ErrConnectionClosed", err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if !returned.Load() {
					t.Error("the tool never returned: its context did not end")
				}
				if got := busy.receive(t); len(got) != 0 {
					t.Errorf("the client of the closed session received %q", contents(got))
				}
			})
		})
	}
}

func TestServerTinyIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.IdleTimeout = time.Millisecond
		opts.Info.Name = "My server"
		server, serverKey := startServer(t, opts)
		client := newPeer(t, pool)

		for i := range 3 { // each time, the client comes back to a new session
			client.send(t, serverKey, toolCall(i, "echo", `{"message":"hi"}`))
			synctest.Wait()
			conn := server.connection(client.pubKey)
			if conn == nil {
				t.Fatal("the client has no session")
			}
			reply := client.receiveOne(t)
			if reply.Content != toolResult(i, "hi") || reply.Tags.Find("name") == nil {
				t.Errorf("received %v, want a first reply", reply)
			}
			time.Sleep(time.Second)
			if !conn.closed() || server.openSessions() != 0 {
				t.Error("the idle session is still open")
			}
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
		// The response to our own request 1 is dropped too. The client's request 1 must stay open.
		conn := server.connection(slow.pubKey)
		write(t, conn, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		slow.send(t, serverKey, response, eTag(slow.receiveOne(t)))
		synctest.Wait()
		if conn.startAnswer(core.RequestID(decode(t, response))) == nil {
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
		if conn.busy() {
			t.Error("the lost reply keeps the session open")
		}
		client.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`)) // the client tries again with the same id
		reply := client.receiveOne(t)
		if reply.Content != toolResult(1, "hi") {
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

// A session that was replaced closes after it tried to send its last response, also
// when that failed.
func TestServerFailedPublishAfterReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		client := newPeer(t, relays)
		pool := &flakyPool{Pool: relays}
		server, serverKey, conns := openConn(t, pool)
		client.send(t, serverKey, toolCall(1, "echo", `{}`))
		old := <-conns
		client.send(t, serverKey, initialize)
		<-conns
		pool.down = true
		if err := old.Write(t.Context(), decode(t, `{"jsonrpc":"2.0","id":1,"result":{}}`)); !errors.Is(err, mcp.ErrConnectionClosed) {
			t.Errorf("Write error = %v, want ErrConnectionClosed", err)
		}
		synctest.Wait()
		if open := server.openSessions(); open != 1 {
			t.Errorf("%d sessions are open, want only the new one", open)
		}
	})
}

// A client that got no reply tries again with the same id. The MCP side must see that
// id: a cancellation names it.
func TestServerSameIDAfterFailedPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		client := newPeer(t, relays)
		pool := &flakyPool{Pool: relays, down: true}
		_, serverKey, conns := openConn(t, pool)
		first, second := toolCall(1, "echo", `{"message":"lost"}`), toolCall(1, "echo", `{"message":"hi"}`)
		client.send(t, serverKey, first)
		conn := <-conns
		if err := conn.Write(t.Context(), decode(t, `{"jsonrpc":"2.0","id":1,"result":{}}`)); !errors.Is(err, errRejected) {
			t.Errorf("Write error = %v, want errRejected", err)
		}
		client.send(t, serverKey, second)
		if got, want := readAll(t, conn), []string{first, second}; !slices.Equal(got, want) {
			t.Errorf("the MCP side received %q, want %q", got, want)
		}
	})
}

// The client cancels a request while its response is on the way, and uses the id again.
func TestServerReusedRequestID(t *testing.T) {
	const answer = `{"jsonrpc":"2.0","id":1,"result":{}}`
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		client := newPeer(t, relays)
		_, serverKey, conns := openConn(t, &slowPool{Pool: relays})
		client.send(t, serverKey, toolCall(1, "echo", `{}`))
		conn := <-conns
		first := make(chan error, 1)
		msg := decode(t, answer)
		go func() { first <- conn.Write(t.Context(), msg) }()
		synctest.Wait() // until the first response is on the way

		client.send(t, serverKey, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
		second := client.send(t, serverKey, toolCall(1, "whoami", `{}`))
		if err := <-first; err != nil {
			t.Errorf("first Write: %v", err)
		}
		client.receive(t)
		write(t, conn, answer)
		if reply := client.receiveOne(t); !reflect.DeepEqual(reply.Tags[1], nostr.Tag(eTag(second))) {
			t.Errorf("the tags of the second response are %v, want the second request", reply.Tags)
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

// Run waits for sessions that ignore their context, but not forever.
func TestServerShutdownLimit(t *testing.T) {
	tests := []struct {
		name      string
		busy      time.Duration // how long the session goes on after Run's context ended
		onSession bool          // OnSession is busy, instead of a tool
		waits     time.Duration
		wantErr   string // empty if Run returns nil
	}{
		{name: "a tool returns in time", busy: 3 * time.Second, waits: 3 * time.Second},
		{name: "a tool returns too late", busy: time.Minute, waits: 5 * time.Second, wantErr: "still busy 5s after"},
		{name: "OnSession returns in time", busy: 3 * time.Second, onSession: true, waits: 3 * time.Second},
		{name: "OnSession returns too late", busy: time.Minute, onSession: true, waits: 5 * time.Second, wantErr: "still busy 5s after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "stubborn"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
					<-ctx.Done()
					time.Sleep(tt.busy)
					return nil, nil, nil
				})
				if tt.onSession {
					opts.OnSession = func(ctx context.Context, _ nostr.PubKey, _ mcp.Transport, _ bool) error {
						<-ctx.Done()
						time.Sleep(tt.busy)
						return nil
					}
				}
				server, err := NewServer(opts)
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				serverKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- server.Run(ctx) }()
				synctest.Wait()
				newPeer(t, pool).send(t, serverKey, toolCall(1, "stubborn", `{}`))
				synctest.Wait()

				start := time.Now()
				cancel()
				err = <-done
				if waited := time.Since(start); waited != tt.waits {
					t.Errorf("Run returned after %v, want %v", waited, tt.waits)
				}
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("Run error = %v, want %q", err, tt.wantErr)
				}
				time.Sleep(tt.busy)
				synctest.Wait()
				if open := server.openSessions(); open != 0 {
					t.Errorf("%d sessions are still open", open)
				}
			})
		})
	}
}

// announcementPool holds back announcements and deletions until up is closed.
type announcementPool struct {
	relay.Pool
	up chan struct{}
}

func (p *announcementPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if evt.Kind != core.KindMessage {
		select {
		case <-p.up:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.Pool.Publish(ctx, urls, evt)
}

// An announced server publishes what it offers at the start and deletes it at the end.
// Relays that do not answer delay neither its clients nor, for long, its end.
func TestServerAnnounces(t *testing.T) {
	const never = -1
	announcement := []string{"11316 name support_encryption support_encryption_ephemeral", "11317"}
	tests := []struct {
		name      string
		private   bool          // not announced
		onSession bool          // OnSession instead of MCPServer
		up        time.Duration // when the relay takes the first announcement
		want      []string      // kind and tag names of each announcement
		waits     time.Duration // how long Run goes on after its context ended
		wantLog   string
	}{
		{name: "announced", want: announcement, wantLog: "server is announced"},
		{name: "not announced", private: true},
		{name: "nothing to announce", onSession: true, wantLog: "MCPServer and Upstream are missing"},
		{name: "the relay answers late", up: time.Hour, want: announcement, wantLog: "server is announced"},
		{name: "the relay never answers", up: never, waits: 4 * time.Second, wantLog: "could not delete the announcements"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := &announcementPool{Pool: memrelay.New(), up: make(chan struct{})}
				if tt.up == 0 {
					close(pool.up)
				}
				opts := serverOptions(t, pool)
				opts.Announced, opts.Info.Name, opts.Encryption = !tt.private, "My server", core.EncryptionOptional
				if tt.onSession {
					backend := opts.MCPServer
					opts.MCPServer = nil
					opts.OnSession = func(ctx context.Context, _ nostr.PubKey, transport mcp.Transport, _ bool) error {
						_, err := backend.Connect(ctx, transport, &mcp.ServerSessionOptions{State: statelessState()})
						return err
					}
				}
				var logs strings.Builder
				opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
				server, err := NewServer(opts)
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				serverKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				events, err := pool.Subscribe(t.Context(), testURLs, nostr.Filter{
					Authors: []nostr.PubKey{serverKey},
					Kinds:   []nostr.Kind{core.KindServerAnnouncement, core.KindToolsList, core.KindResourcesList, core.KindResourceTemplatesList, core.KindPromptsList, core.KindDeletion},
				})
				if err != nil {
					t.Fatalf("Subscribe: %v", err)
				}
				received := func() []nostr.Event {
					watcher := &peer{events: events}
					return watcher.receive(t)
				}

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- server.Run(ctx) }()
				synctest.Wait()

				// Clients do not have to wait for the announcement.
				client := newPeer(t, pool)
				client.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`))
				if got := client.receiveOne(t).Content; got != toolResult(1, "hi") {
					t.Errorf("received %q", got)
				}
				if tt.up > 0 {
					if got := received(); len(got) != 0 {
						t.Errorf("announced %q too early", contents(got))
					}
					time.Sleep(tt.up)
					close(pool.up)
				}

				var got, ids []string
				for _, evt := range received() {
					names := []string{fmt.Sprint(int(evt.Kind))}
					for _, tag := range evt.Tags {
						names = append(names, tag[0])
					}
					got = append(got, strings.Join(names, " "))
					ids = append(ids, evt.ID.Hex())
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("announced %q, want %q", got, tt.want)
				}

				start := time.Now()
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run: %v", err)
				}
				if waited := time.Since(start); waited != tt.waits {
					t.Errorf("Run returned after %v, want %v", waited, tt.waits)
				}
				var deleted []string
				for _, evt := range received() {
					if evt.Kind != core.KindDeletion || evt.Content != "Service offline" || len(evt.Tags) != 1 {
						t.Errorf("the last events include %v", evt)
						continue
					}
					deleted = append(deleted, evt.Tags[0][1])
				}
				slices.Sort(ids)
				slices.Sort(deleted) // deletions are sent at the same time
				if !slices.Equal(deleted, ids) {
					t.Errorf("deleted %q, want %q", deleted, ids)
				}
				if tt.wantLog != "" && !strings.Contains(logs.String(), tt.wantLog) {
					t.Errorf("the log does not say %q: %s", tt.wantLog, logs.String())
				}
			})
		})
	}
}

// metadataPool refuses every event that is not a message.
type metadataPool struct{ relay.Pool }

func (p metadataPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if evt.Kind != core.KindMessage {
		return errors.New("refused")
	}
	return p.Pool.Publish(ctx, urls, evt)
}

// A relay that refuses the relay list and the profile does not stop the server.
func TestServerMetadataFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := metadataPool{memrelay.New()}
		opts := serverOptions(t, pool)
		opts.Profile = map[string]any{"name": "My server"}
		var logs strings.Builder
		opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		_, serverKey := startServer(t, opts)

		client := newPeer(t, pool)
		client.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`))
		if got := client.receiveOne(t).Content; got != toolResult(1, "hi") {
			t.Errorf("received %q", got)
		}
		for _, want := range []string{"could not publish the relay list", "could not publish the profile", "refused"} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log does not say %q: %s", want, logs.String())
			}
		}
	})
}

// Run leaves no goroutine behind, however its sessions ended. The other tests in
// this file check that too: synctest.Test fails when a goroutine never ends.
func TestServerLeaksNoGoroutines(t *testing.T) {
	const (
		clients   = 20
		tolerance = 2 // for the Go runtime
	)
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.MaxSessions = clients - 5 // the first five are evicted
		opts.IdleTimeout = time.Minute
		serverKey, err := opts.Signer.GetPublicKey(t.Context())
		if err != nil {
			t.Fatalf("GetPublicKey: %v", err)
		}
		server, err := NewServer(opts)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		var peers []*peer
		for range clients {
			peers = append(peers, newPeer(t, pool))
		}
		synctest.Wait()
		before := runtime.NumGoroutine()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- server.Run(ctx) }()
		synctest.Wait()
		for i, client := range peers {
			client.send(t, serverKey, toolCall(1, "wait", `{"seconds":3600}`))
			if i%2 == 0 {
				client.send(t, serverKey, initialize) // replaces the session
			}
			synctest.Wait()
		}
		time.Sleep(2 * time.Minute) // the sessions without a running tool are idle for too long
		synctest.Wait()
		if during := runtime.NumGoroutine(); during < before+clients/4 {
			t.Fatalf("%d goroutines while the server runs and %d before: the test measures nothing", during, before)
		}

		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
		synctest.Wait()
		if after := runtime.NumGoroutine(); after > before+tolerance {
			t.Errorf("%d goroutines after Run, %d before", after, before)
		}
	})
}
