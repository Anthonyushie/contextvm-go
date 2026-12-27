package transport

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
)

// emulated is the result of the TypeScript SDK's createEmulatedResponse.
const emulated = `{"protocolVersion":"2025-11-25","serverInfo":{"name":"Emulated-Stateless-Server","version":"1.0.0"},"capabilities":{"tools":{"listChanged":true},"prompts":{"listChanged":true},"resources":{"subscribe":true,"listChanged":true}}}`

// What a stateless connection answers itself, and what goes to the server.
func TestStatelessHandshake(t *testing.T) {
	tests := []struct {
		name    string
		message string
		answer  string // what Read returns
		sent    bool   // the server gets the message
	}{
		{name: "initialize", message: initialize, answer: `{"jsonrpc":"2.0","id":"init","result":` + emulated + `}`},
		{name: "initialize with a number as id", message: `{"jsonrpc":"2.0","id":0,"method":"initialize"}`, answer: `{"jsonrpc":"2.0","id":0,"result":` + emulated + `}`},
		{name: "initialized", message: initialized},
		{name: "server/discover", message: discover, answer: `{"jsonrpc":"2.0","id":"discover","error":{"code":-32601,"message":"server/discover is not available in stateless mode"}}`},
		{name: "other request", message: request, sent: true},
		{name: "ping", message: `{"jsonrpc":"2.0","id":1,"method":"ping"}`, sent: true},
		{name: "other notification", message: notification, sent: true},
		{name: "initialize without an id", message: `{"jsonrpc":"2.0","method":"initialize"}`, sent: true}, // as in TypeScript
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				opts.Stateless = true
				conn := connect(t, newTransport(t, opts))
				write(t, conn, tt.message)

				var want []string
				if tt.answer != "" {
					want = []string{tt.answer}
				}
				if got := readAll(t, conn); !slices.Equal(got, want) {
					t.Errorf("Read returned %q, want %q", got, want)
				}
				want = nil
				if tt.sent {
					want = []string{tt.message}
				}
				if got := contents(server.receive(t)); !slices.Equal(got, want) {
					t.Errorf("the server received %q, want %q", got, want)
				}
			})
		})
	}
}

// The first message that the server gets is a normal request, so that one has to say
// what we support.
func TestStatelessCapabilityTags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		opts := testOptions(t, pool, server.pubKey)
		opts.Stateless = true
		opts.Encryption = core.EncryptionOptional
		conn := connect(t, newTransport(t, opts))
		for _, content := range []string{discover, initialize, initialized, request} {
			write(t, conn, content)
		}
		evt, _ := server.open(t, server.receiveOne(t))
		if evt.Content != request || !core.LearnCapabilities(plainTags(evt)).EphemeralEncryption {
			t.Errorf("the server received %v, want the request with our capabilities", evt)
		}
	})
}

// Write must not hang when nobody reads the answers.
func TestStatelessWriteWithFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opts := testOptions(t, memrelay.New(), nostr.Generate().Public())
		opts.Stateless = true
		conn := connect(t, newTransport(t, opts))
		for range inboundBuffer {
			write(t, conn, initialize)
		}

		start := time.Now()
		err := conn.Write(t.Context(), decode(t, initialize))
		if !errors.Is(err, errRejected) || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != core.Timeout {
			t.Errorf("Write returned %v after %v, want a timeout after %v", err, time.Since(start), core.Timeout)
		}

		time.AfterFunc(time.Second, func() { conn.Close() })
		if err := conn.Write(t.Context(), decode(t, initialize)); !errors.Is(err, mcp.ErrConnectionClosed) {
			t.Errorf("Write returned %v while the connection closed, want ErrConnectionClosed", err)
		}
		if err := conn.Write(t.Context(), decode(t, initialize)); !errors.Is(err, mcp.ErrConnectionClosed) {
			t.Errorf("Write returned %v after Close, want ErrConnectionClosed", err)
		}
	})
}

// sentPool remembers the methods that go through Publish.
type sentPool struct {
	relay.Pool
	mu      sync.Mutex
	methods []string
}

func (p *sentPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	msg, err := core.DecodeContent(evt.Content)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.methods = append(p.methods, core.Method(msg))
	p.mu.Unlock()
	return p.Pool.Publish(ctx, urls, evt)
}

func (p *sentPool) take() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	methods := p.methods
	p.methods = nil
	return methods
}

// The MCP SDK's client and server with our transports between them.
func TestStatelessMCPSession(t *testing.T) {
	info := core.ServerInfo{Name: "My server", About: "Does things", Website: "https://example.com", Picture: "https://example.com/p.png"}
	tests := []struct {
		name            string
		stateless       bool
		protocolVersion string // empty means the newest
		wantName        string // in the MCP session
		wantVersion     string // of the MCP session
		wantHandshake   []string
	}{
		{name: "stateless", stateless: true, wantName: "Emulated-Stateless-Server", wantVersion: "2025-11-25"},
		{name: "stateless with an older MCP version", stateless: true, protocolVersion: "2025-11-25", wantName: "Emulated-Stateless-Server", wantVersion: "2025-11-25"},
		{name: "not stateless", wantName: "test-server", wantVersion: "2026-07-28", wantHandshake: []string{"server/discover"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				serverOpts := serverOptions(t, pool)
				serverOpts.Info = info
				_, serverKey := startServer(t, serverOpts)
				sent := &sentPool{Pool: pool}
				opts := testOptions(t, sent, serverKey)
				opts.Stateless = tt.stateless
				transport := newTransport(t, opts)

				client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
				session, err := client.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: tt.protocolVersion})
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				defer session.Close()
				if got := sent.take(); !slices.Equal(got, tt.wantHandshake) {
					t.Errorf("Connect sent %q, want %q", got, tt.wantHandshake)
				}
				if got := session.InitializeResult(); got.ServerInfo.Name != tt.wantName || got.ProtocolVersion != tt.wantVersion {
					t.Errorf("the session has the server %q and MCP %s, want %q and %s", got.ServerInfo.Name, got.ProtocolVersion, tt.wantName, tt.wantVersion)
				}
				if got, _ := transport.ServerInfo(); tt.stateless && got != (core.ServerInfo{}) {
					t.Errorf("server info before the first message = %+v, want none", got)
				}

				if got := callText(t, session, "echo", map[string]any{"message": "hi"}); got != "hi" {
					t.Errorf("echo = %q, want hi", got)
				}
				if got := sent.take(); !slices.Equal(got, []string{"tools/call"}) {
					t.Errorf("the call sent %q, want only tools/call", got)
				}
				if got, _ := transport.ServerInfo(); got != info {
					t.Errorf("server info = %+v, want %+v", got, info)
				}
			})
		})
	}
}

// Nothing goes to the server, so connecting takes no time even when there is none.
func TestStatelessConnectWithoutServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opts := testOptions(t, memrelay.New(), nostr.Generate().Public())
		opts.Stateless = true
		start := time.Now()
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), newTransport(t, opts), nil)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer session.Close()
		if took := time.Since(start); took != 0 {
			t.Errorf("Connect took %v, want no waiting", took)
		}
		if _, err := session.ListTools(t.Context(), nil); err == nil {
			t.Error("ListTools worked without a server")
		}
	})
}

func TestClientLearnsServerInfo(t *testing.T) {
	name, second := []string{"name", "My server"}, []string{"name", "Second"}
	about := []string{"about", "Does things"}
	encryption, ephemeral := []string{"support_encryption"}, []string{"support_encryption_ephemeral"}
	oversized, openStream := []string{"support_oversized_transfer"}, []string{"support_open_stream"}
	tests := []struct {
		name             string
		known            core.PeerCapabilities // ClientOptions.ServerCapabilities
		messages         [][][]string          // the tags of each message from the server
		fromStranger     bool
		wantInfo         core.ServerInfo
		wantCapabilities core.PeerCapabilities
	}{
		{name: "nothing yet"},
		{name: "only the announcement", known: core.PeerCapabilities{Encryption: true}, wantCapabilities: core.PeerCapabilities{Encryption: true}},
		{name: "message without such tags", messages: [][][]string{{}}},
		{
			name:             "everything",
			messages:         [][][]string{{name, about, encryption, ephemeral, oversized, openStream}},
			wantInfo:         core.ServerInfo{Name: "My server", About: "Does things"},
			wantCapabilities: core.PeerCapabilities{Encryption: true, EphemeralEncryption: true, OversizedTransfer: true, OpenStream: true},
		},
		{
			name:             "later messages have no tags",
			messages:         [][][]string{{name, encryption}, {}, {}},
			wantInfo:         core.ServerInfo{Name: "My server"},
			wantCapabilities: core.PeerCapabilities{Encryption: true},
		},
		{name: "a later name does not count", messages: [][][]string{{name}, {second, about}}, wantInfo: core.ServerInfo{Name: "My server"}},
		{
			name:             "added to the announcement",
			known:            core.PeerCapabilities{Encryption: true},
			messages:         [][][]string{{ephemeral}},
			wantCapabilities: core.PeerCapabilities{Encryption: true, EphemeralEncryption: true},
		},
		{name: "someone else", messages: [][][]string{{name, encryption}}, fromStranger: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				opts.ServerCapabilities = tt.known
				transport := newTransport(t, opts)
				if info, capabilities := transport.ServerInfo(); info != (core.ServerInfo{}) || capabilities != tt.known {
					t.Errorf("before Connect: ServerInfo returned %+v and %+v", info, capabilities)
				}
				conn := connect(t, transport)
				clientKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				sender := server
				if tt.fromStranger {
					sender = newPeer(t, pool)
				}
				for _, tags := range tt.messages {
					sender.send(t, clientKey, notification, tags...)
				}
				readAll(t, conn)

				for from, serverInfo := range map[string]func() (core.ServerInfo, core.PeerCapabilities){
					"connection": conn.(*clientConn).ServerInfo,
					"transport":  transport.ServerInfo,
				} {
					info, capabilities := serverInfo()
					if info != tt.wantInfo || capabilities != tt.wantCapabilities {
						t.Errorf("%s: ServerInfo returned %+v and %+v, want %+v and %+v", from, info, capabilities, tt.wantInfo, tt.wantCapabilities)
					}
				}
			})
		})
	}
}
