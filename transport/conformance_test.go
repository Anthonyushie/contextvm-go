package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/internal/queue"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case.

// customKeyer is a Keyer that is not from package signer.
type customKeyer struct{ nostr.Keyer }

// src/transport/base-nostr-transport.test.ts: "NostrClientTransport accepts a hex string signer",
// "NostrClientTransport accepts a NostrSigner instance" and "hex string signer produces correct public key"
func TestConformanceBaseTransport_Signer(t *testing.T) {
	tests := []struct {
		name string
		wrap func(nostr.Keyer) nostr.Keyer
	}{
		{name: "hex key", wrap: func(k nostr.Keyer) nostr.Keyer { return k }},
		{name: "any Keyer", wrap: func(k nostr.Keyer) nostr.Keyer { return customKeyer{k} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				keys := signer.Generate()
				k, err := signer.New(t.Context(), keys.SecretHex, nil)
				if err != nil {
					t.Fatalf("signer.New: %v", err)
				}
				opts := testOptions(t, pool, server.pubKey)
				opts.Signer = tt.wrap(k)
				write(t, connect(t, newTransport(t, opts)), request)
				if evt := <-server.events; evt.PubKey.Hex() != keys.PubKeyHex {
					t.Errorf("the message is signed by %s, want %s", evt.PubKey.Hex(), keys.PubKeyHex)
				}
			})
		})
	}
}

// startAddServer runs an MCP server with one tool, "add", for the 2025-11-25 protocol. The server stops
// when stop is called.
func startAddServer(t *testing.T, pool relay.Pool, keys signer.Keys, name string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	k, err := signer.New(ctx, keys.SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	server := &peer{pool: pool, signer: k}
	server.events, err = pool.Subscribe(ctx, testURLs, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage},
		Tags:  nostr.TagMap{core.TagPubKey: {keys.PubKeyHex}},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	server.serve(t, func(evt nostr.Event) []nostr.Event {
		req, ok := decode(t, evt.Content).(*jsonrpc.Request)
		if !ok || !req.ID.IsValid() {
			return nil
		}
		resp := &jsonrpc.Response{ID: req.ID}
		switch req.Method {
		case "initialize":
			resp.Result = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"` + name + `","version":"1"}}`)
		case "tools/list":
			resp.Result = json.RawMessage(`{"tools":[{"name":"add","inputSchema":{"type":"object"}}]}`)
		case "tools/call":
			var params struct{ Arguments struct{ A, B int } }
			if err := json.Unmarshal(req.Params, &params); err != nil {
				t.Errorf("reading the arguments: %v", err)
			}
			resp.Result = json.RawMessage(fmt.Sprintf(`{"content":[{"type":"text","text":"%d"}]}`, params.Arguments.A+params.Arguments.B))
		default:
			resp.Error = &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
		}
		content, err := core.EncodeContent(resp)
		if err != nil {
			t.Errorf("EncodeContent: %v", err)
		}
		return []nostr.Event{server.event(t, evt, core.KindMessage, content, eTag(evt))}
	})
	return cancel
}

// src/transport/nostr-client-transport.test.ts: "should handle server restart and continue processing
// requests"
func TestConformanceClient_ServerRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		keys := signer.Generate()
		pubKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
		if err != nil {
			t.Fatalf("PubKeyFromHex: %v", err)
		}
		stop := startAddServer(t, pool, keys, "first")
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), newTransport(t, testOptions(t, pool, pubKey)), nil)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer session.Close()
		if _, err := session.ListTools(t.Context(), nil); err != nil {
			t.Fatalf("ListTools: %v", err)
		}

		stop()
		synctest.Wait()
		startAddServer(t, pool, keys, "second")

		tools, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatalf("ListTools after the restart: %v", err)
		}
		if len(tools.Tools) != 1 {
			t.Errorf("got %d tools after the restart, want 1", len(tools.Tools))
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "add", Arguments: map[string]int{"a": 5, "b": 3}})
		if err != nil {
			t.Fatalf("CallTool after the restart: %v", err)
		}
		if text, ok := result.Content[0].(*mcp.TextContent); !ok || text.Text != "8" {
			t.Errorf("the tool returned %+v, want the text 8", result.Content[0])
		}
	})
}

// src/transport/nostr-client-transport.test.ts: "should drop correlated notifications (with e tag) when e
// is unknown", "should route correlated notifications (with e tag) when e matches a pending request",
// "should route uncorrelated notifications (without e tag) as notifications" and "forwards open-stream
// progress notifications to the upstream transport handlers"
//
// src/transport/nostr-client/inbound-notification-dispatcher.test.ts: "does not intercept notifications
// that do not carry a progress frame"
func TestConformanceClient_Notifications(t *testing.T) {
	const (
		paymentRequired = `{"jsonrpc":"2.0","method":"notifications/payment_required","params":{"amount":1,"pay_req":"lnbc1","pmi":"bitcoin-lightning-bolt11"}}`
		openStreamPing  = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"2","progress":1,"cvm":{"type":"open-stream","frameType":"ping","nonce":"2:1"}}}`
		progress        = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"2","progress":1}}`
	)
	tests := []struct {
		name    string
		content string
		eTag    func(req nostr.Event) [][]string
		want    []string
	}{
		{name: "unknown e tag", content: paymentRequired, eTag: func(nostr.Event) [][]string { return [][]string{{"e", strings.Repeat("0", 64)}} }},
		{name: "e tag of a pending request", content: paymentRequired, eTag: func(req nostr.Event) [][]string { return [][]string{eTag(req)} }, want: []string{paymentRequired}},
		{name: "no e tag", content: paymentRequired, eTag: func(nostr.Event) [][]string { return nil }, want: []string{paymentRequired}},
		{name: "open-stream frame", content: openStreamPing, eTag: func(req nostr.Event) [][]string { return [][]string{eTag(req)} }, want: []string{openStreamPing}},
		{name: "progress without a frame", content: progress, eTag: func(req nostr.Event) [][]string { return [][]string{eTag(req)} }, want: []string{progress}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				server.serve(t, func(req nostr.Event) []nostr.Event {
					return []nostr.Event{server.event(t, req, core.KindMessage, tt.content, tt.eTag(req)...)}
				})
				conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))
				write(t, conn, request)
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// feedPool delivers the events that a test sends to feed, without checking them.
type feedPool struct {
	relay.Pool
	feed chan nostr.Event
}

func (p feedPool) Subscribe(ctx context.Context, _ []string, _ nostr.Filter) (<-chan nostr.Event, error) {
	out := make(chan nostr.Event)
	go queue.Run(ctx, p.feed, out)
	return out, nil
}

// src/transport/nostr-transport-deduplication.test.ts: "client: drops duplicate plain inbound deliveries
// before dispatch", "server & client: quiet-period wall-clock advance (>2 hours) does not expire retained
// events" and "server & client: skewed-clock events (>30 minutes behind watermark) are still accepted"
func TestConformanceDeduplication_Client(t *testing.T) {
	const (
		first  = `{"jsonrpc":"2.0","method":"notifications/first"}`
		second = `{"jsonrpc":"2.0","method":"notifications/second"}`
	)
	type delivery struct {
		content   string
		createdAt time.Duration // relative to the start; the same content and time is the same event
		wait      time.Duration // before the delivery
	}
	tests := []struct {
		name       string
		deliveries []delivery
		want       []string
	}{
		{name: "duplicate", deliveries: []delivery{{content: first}, {content: first}}, want: []string{first}},
		{name: "duplicate after a quiet period", deliveries: []delivery{{content: first}, {content: first, wait: 3 * time.Hour}}, want: []string{first}},
		{name: "skewed clock", deliveries: []delivery{{content: first}, {content: second, createdAt: -40 * time.Minute}}, want: []string{first, second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := newPeer(t, memrelay.New())
				pool := feedPool{Pool: server.pool, feed: make(chan nostr.Event)}
				conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))
				start := time.Now()
				var got []string
				for _, d := range tt.deliveries {
					time.Sleep(d.wait)
					template := core.EventTemplate{Kind: core.KindMessage, Content: d.content, CreatedAt: start.Add(d.createdAt).Unix()}
					evt, err := signer.Sign(t.Context(), server.signer, template)
					if err != nil {
						t.Fatalf("Sign: %v", err)
					}
					pool.feed <- evt
					got = append(got, readAll(t, conn)...)
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
				if newest := conn.(*clientConn).seen.newest; int64(newest) != start.Unix() {
					t.Errorf("the newest message is from %d, want the time of the first message, %d", newest, start.Unix())
				}
			})
		})
	}
}

// src/transport/nostr-client/correlation-store.test.ts: "stores request with eventId", "stores initialize
// request flag", "restores original request id", "returns false for unknown eventId" and "removes request
// after resolution"
func TestConformanceCorrelation_Response(t *testing.T) {
	const (
		initialize = `{"jsonrpc":"2.0","id":"req2","method":"initialize"}`
		ping       = `{"jsonrpc":"2.0","id":42,"method":"ping"}`
	)
	tests := []struct {
		name     string
		request  string
		response string
		unknown  bool // the e tag names another event
		times    int  // how many responses arrive
		want     []string
	}{
		{name: "matched by the e tag", request: ping, response: `{"jsonrpc":"2.0","id":42,"result":{}}`, times: 1, want: []string{`{"jsonrpc":"2.0","id":42,"result":{}}`}},
		{name: "initialize", request: initialize, response: `{"jsonrpc":"2.0","id":"wrong","result":{}}`, times: 1, want: []string{`{"jsonrpc":"2.0","id":"req2","result":{}}`}},
		{name: "another JSON-RPC id", request: ping, response: `{"jsonrpc":"2.0","id":-1,"result":{}}`, times: 1, want: []string{`{"jsonrpc":"2.0","id":42,"result":{}}`}},
		{name: "unknown e tag", request: ping, response: `{"jsonrpc":"2.0","id":42,"result":{}}`, unknown: true, times: 1},
		{name: "second response", request: ping, response: `{"jsonrpc":"2.0","id":42,"result":{"n":%d}}`, times: 2, want: []string{`{"jsonrpc":"2.0","id":42,"result":{"n":0}}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				server.serve(t, func(req nostr.Event) []nostr.Event {
					tag := eTag(req)
					if tt.unknown {
						tag = []string{"e", strings.Repeat("0", 64)}
					}
					var events []nostr.Event
					for i := range tt.times {
						content := strings.Replace(tt.response, "%d", fmt.Sprint(i), 1)
						events = append(events, server.event(t, req, core.KindMessage, content, tag))
					}
					return events
				})
				conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))
				write(t, conn, tt.request)
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// src/transport/nostr-client/correlation-store.test.ts: "removes existing request", "removes all pending
// requests" and "triggers onRequestEvicted when limit reached"
func TestConformanceCorrelation_ForgetsRequest(t *testing.T) {
	tests := []struct {
		name        string
		unconfirmed bool                                          // no relay confirms the request, so Write fails
		forget      func(t *testing.T, conn mcp.Connection) error // after Write
		wantErr     error                                         // from Read, when the late response arrives
	}{
		{
			name:        "publishing failed",
			unconfirmed: true,
			forget:      func(*testing.T, mcp.Connection) error { return nil },
			wantErr:     context.DeadlineExceeded,
		},
		{
			name: "expired",
			forget: func(t *testing.T, conn mcp.Connection) error {
				msg, err := conn.Read(t.Context())
				var respErr *jsonrpc.Error
				if resp, ok := msg.(*jsonrpc.Response); !ok || !errors.As(resp.Error, &respErr) || respErr.Code != codeRequestTimeout {
					t.Errorf("received %+v, want a timeout error", msg)
				}
				return err
			},
			wantErr: context.DeadlineExceeded,
		},
		{
			name:    "connection closed",
			forget:  func(_ *testing.T, conn mcp.Connection) error { return conn.Close() },
			wantErr: mcp.ErrConnectionClosed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				memory := memrelay.New()
				server := newPeer(t, memory)
				opts := testOptions(t, memory, server.pubKey)
				if tt.unconfirmed {
					opts.Pool = unconfirmedPool{memory}
				}
				conn := connect(t, newTransport(t, opts))
				if err := conn.Write(t.Context(), decode(t, request)); (err != nil) != tt.unconfirmed {
					t.Fatalf("Write error = %v, want an error: %v", err, tt.unconfirmed)
				}
				req := <-server.events
				if err := tt.forget(t, conn); err != nil {
					t.Fatalf("forgetting the request: %v", err)
				}

				late := server.event(t, req, core.KindMessage, response, eTag(req))
				if err := memory.Publish(t.Context(), testURLs, late); err != nil {
					t.Fatalf("Publish: %v", err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				if msg, err := conn.Read(ctx); !errors.Is(err, tt.wantErr) {
					t.Errorf("Read = %+v, %v, want no message and the error %v", msg, err, tt.wantErr)
				}
			})
		})
	}
}

// src/transport/nostr-client/stateless-mode-handler.test.ts: "returns response with correct request id",
// "returns true for initialize request", "returns true for notifications/initialized" and
// "returns false for other methods"
//
// What a stateless connection answers itself, and what goes to the server.
func TestConformanceStateless_Handshake(t *testing.T) {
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

// src/transport/nostr-client-transport.test.ts: "should connect and list tools in stateless mode", "learns
// discovery tags from first stateless server response" and "learns discovery tags from first stateless
// response with progress token"
//
// The first request is all that goes over the relay, and its answer says who the server is.
func TestConformanceStateless_FirstRequest(t *testing.T) {
	info := core.ServerInfo{
		Name: "Stateless Discovery Server", About: "Learns metadata from first response",
		Website: "https://example.com/stateless", Picture: "https://example.com/stateless.png",
	}
	listTools := func(t *testing.T, session *mcp.ClientSession) {
		result, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		var names []string
		for _, tool := range result.Tools {
			names = append(names, tool.Name)
		}
		if want := []string{"echo", "wait", "whoami"}; !slices.Equal(names, want) {
			t.Errorf("the tools are %q, want %q", names, want)
		}
	}
	callWithToken := func(t *testing.T, session *mcp.ClientSession) {
		params := &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "hi"}}
		params.SetProgressToken("token")
		result, err := session.CallTool(t.Context(), params)
		if err != nil || result.IsError {
			t.Errorf("CallTool returned %+v and %v", result, err)
		}
	}
	tests := []struct {
		name       string
		encryption core.EncryptionMode // of the client
		send       func(*testing.T, *mcp.ClientSession)
	}{
		{name: "list tools", encryption: core.EncryptionDisabled, send: listTools},
		{name: "call with a progress token", encryption: core.EncryptionOptional, send: callWithToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				serverOpts := serverOptions(t, pool)
				serverOpts.Info, serverOpts.Encryption = info, core.EncryptionOptional
				_, serverKey := startServer(t, serverOpts)
				messages := observe(t, pool, serverKey)

				opts := testOptions(t, pool, serverKey)
				opts.Stateless, opts.Encryption = true, tt.encryption
				transport := newTransport(t, opts)
				client := mcp.NewClient(&mcp.Implementation{Name: "Stateless-Client", Version: "1.0.0"}, nil)
				session, err := client.Connect(t.Context(), transport, nil)
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				defer session.Close()
				tt.send(t, session)

				if toServer, toClient := messages(); len(toServer) != 1 || len(toClient) != 1 {
					t.Errorf("%d messages went to the server and %d to the client, want one each", len(toServer), len(toClient))
				}
				got, capabilities := transport.ServerInfo()
				if want := (core.PeerCapabilities{Encryption: true, EphemeralEncryption: true}); got != info || capabilities != want {
					t.Errorf("ServerInfo returned %+v and %+v, want %+v and %+v", got, capabilities, info, want)
				}
			})
		})
	}
}

// src/transport/nostr-client-transport.test.ts: "uses nprofile relay hints when no operational relays are
// configured", "getOperationalRelayUrls returns configured URLs before start and resolved hints after",
// "getOperationalRelayUrls returns resolved URLs after resolution swaps the handler", "explicit discovery
// relays override bootstrap discovery relays", "stores configured fallback operational relays separately
// from discovery relays", "resolves relay-list metadata from discovery relays when no operational relays are
// configured", "uses fallback operational relays when discovery does not resolve a usable relay list",
// "prefers discovery relays over fallback relays when discovery resolves first", "uses fallback relays when
// CEP-17 discovery returns no operational relays" and "uses CEP-17 discovered relays even when fallback
// relays connect first"
//
// Where the relays come from. The server's list is on both discovery relays, unless the test says otherwise.
func TestConformanceRelays_Order(t *testing.T) {
	configured := []string{"ws://configured-1", "ws://configured-2"}
	hints := []string{"ws://hint-1", "ws://hint-2"}
	listed := []string{"ws://listed-1", "ws://listed-2"}
	fallback := []string{"ws://fallback-1", "ws://fallback-2"}
	discoveryRelays := []string{discoveryA, discoveryB}
	tests := []struct {
		name       string
		configured []string
		hints      []string
		listed     []string
		discovery  []string
		fallback   []string
		want       []string
		noLookup   bool          // must not look for the server's list
		delay      time.Duration // before the discovery relays answer
		wantErr    string
	}{
		{name: "configured relays win", configured: configured, hints: hints, listed: listed, discovery: discoveryRelays, fallback: fallback, want: configured, noLookup: true},
		{name: "then the hints", hints: hints, listed: listed, discovery: discoveryRelays, fallback: fallback, want: hints, noLookup: true},
		{name: "then the server's list", listed: listed, discovery: discoveryRelays, fallback: fallback, want: listed},
		{name: "then the fallback relays", discovery: discoveryRelays, fallback: fallback, want: fallback},
		{name: "then the discovery relays", discovery: discoveryRelays, want: discoveryRelays},
		{name: "nothing", wantErr: "no relays are given"},

		{name: "discovery relays are slow", listed: listed, discovery: discoveryRelays, fallback: fallback, delay: 5 * time.Second, want: listed},
		{name: "no discovery relays", listed: listed, fallback: fallback, want: fallback, noLookup: true},
		{name: "one discovery relay", listed: listed, discovery: []string{discoveryB}, fallback: fallback, want: listed},
		{name: "configured relays stay as they are", configured: []string{"relay.example.com/"}, want: []string{"relay.example.com/"}, noLookup: true},
		{name: "invalid hints", hints: []string{"", "not a url", "https://hint", "ws://"}, listed: listed, discovery: discoveryRelays, want: listed},
		{name: "one invalid hint", hints: []string{"mailto:me", "ws://hint-1", "ws://hint-1/"}, want: []string{"ws://hint-1"}, noLookup: true},
		{name: "invalid list", listed: []string{"not a url", "relay.example.com"}, discovery: discoveryRelays, fallback: fallback, want: fallback},
		{name: "list with one invalid url", listed: []string{"ftp://listed", "ws://listed-1"}, discovery: discoveryRelays, fallback: fallback, want: []string{"ws://listed-1"}},
		{name: "list with marks", listed: []string{"ws://read read", "ws://listed-1", "ws://write write"}, discovery: discoveryRelays, want: []string{"ws://listed-1"}},
		{name: "list with only marks", listed: []string{"ws://write write", "ws://read read"}, discovery: discoveryRelays, want: []string{"ws://read", "ws://write"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				relays := memrelay.New()
				server := newPeer(t, relays)
				if tt.listed != nil {
					if err := relays.Publish(t.Context(), discoveryRelays, relayList(t, server.signer, time.Now(), tt.listed...)); err != nil {
						t.Fatalf("Publish: %v", err)
					}
				}
				var pool relay.Pool = slowLookup{Pool: relays, delay: tt.delay}
				if tt.noLookup {
					pool = noPool{t: t}
				}
				got, pubKey, err := ResolveRelays(t.Context(), pool, nip19.EncodeNprofile(server.pubKey, tt.hints), tt.configured, tt.discovery, tt.fallback)
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Errorf("ResolveRelays returned %v and %v, want the error %q", got, err, tt.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatalf("ResolveRelays: %v", err)
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("relays = %v, want %v", got, tt.want)
				}
				if pubKey != server.pubKey {
					t.Errorf("public key = %s, want %s", pubKey.Hex(), server.pubKey.Hex())
				}
			})
		})
	}
}

// src/transport/nostr-client/server-identity.test.ts: "accepts a valid 64-character lowercase hex pubkey",
// "accepts uppercase and mixed-case hex pubkeys", "accepts a valid npub and returns the underlying pubkey",
// "accepts an nprofile with relay hints", "accepts an nprofile without relay hints", "throws the stable
// transport-facing error for malformed input", "throws for unsupported nip19 identifiers (e.g. nsec)",
// "throws for empty input", "throws for hex input that is too short or too long" and "throws for non-hex
// characters of the right length"
func TestConformanceServerIdentity_Parse(t *testing.T) {
	keys := signer.Generate()
	hex := keys.PubKeyHex
	pubKey, err := nostr.PubKeyFromHex(hex)
	if err != nil {
		t.Fatalf("PubKeyFromHex: %v", err)
	}
	relays := []string{"wss://relay.one.example", "wss://relay.two.example"}
	tests := []struct {
		name       string
		input      string
		valid      bool
		wantRelays []string
	}{
		{name: "hex", input: hex, valid: true},
		{name: "upper case hex", input: strings.ToUpper(hex), valid: true},
		{name: "mixed case hex", input: hex[:32] + strings.ToUpper(hex[32:]), valid: true},
		{name: "npub", input: keys.Npub, valid: true},
		{name: "nprofile with relays", input: nip19.EncodeNprofile(pubKey, relays), valid: true, wantRelays: relays},
		{name: "nprofile without relays", input: nip19.EncodeNprofile(pubKey, nil), valid: true},
		{name: "malformed", input: "not-a-valid-identity"},
		{name: "nsec", input: keys.Nsec},
		{name: "empty", input: ""},
		{name: "too short", input: hex[:63]},
		{name: "too long", input: hex + "a"},
		{name: "not hex", input: strings.Repeat("g", 64)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotRelays, err := parseServer(tt.input)
			if !tt.valid {
				if want := "server is not a valid npub, nprofile or hex public key"; err == nil || err.Error() != want {
					t.Errorf("error = %v, want %q", err, want)
				}
				return
			}
			if err != nil || got != pubKey || !slices.Equal(gotRelays, tt.wantRelays) {
				t.Errorf("parseServer returned %s, %q and %v, want %s and %q", got.Hex(), gotRelays, err, hex, tt.wantRelays)
			}
		})
	}
}

// src/transport/nostr-client/server-metadata-store.test.ts: "starts with default", "oversized-transfer
// support stays enabled after false updates", "open-stream support stays enabled after false updates",
// "reads descriptive tags from the initialize event and uses the first match" and "encryption support
// requires one-element flag tags"
//
// TestClientLearnsServerInfo has more cases.
func TestConformanceServerMetadata_Tags(t *testing.T) {
	tests := []struct {
		name             string
		messages         [][][]string // the tags of each message from the server
		wantInfo         core.ServerInfo
		wantCapabilities core.PeerCapabilities
	}{
		{name: "nothing received"},
		{
			name: "the first of several tags counts",
			messages: [][][]string{{
				{"name", "Test server"}, {"name", "Latter server"}, {"about", "Test description"},
				{"website", "https://example.com"}, {"website", "https://latterexample.com"}, {"picture", "https://example.com/avatar.png"},
			}},
			wantInfo: core.ServerInfo{
				Name: "Test server", About: "Test description",
				Website: "https://example.com", Picture: "https://example.com/avatar.png",
			},
		},
		{name: "encryption", messages: [][][]string{{{"support_encryption"}}}, wantCapabilities: core.PeerCapabilities{Encryption: true}},
		{name: "ephemeral encryption", messages: [][][]string{{{"support_encryption_ephemeral"}}}, wantCapabilities: core.PeerCapabilities{EphemeralEncryption: true}},
		{name: "flags with a value", messages: [][][]string{{{"support_encryption", "true"}, {"support_encryption_ephemeral", "true"}}}},
		{name: "oversized transfer, then nothing", messages: [][][]string{{{"support_oversized_transfer"}}, {}}, wantCapabilities: core.PeerCapabilities{OversizedTransfer: true}},
		{name: "open stream, then nothing", messages: [][][]string{{{"support_open_stream"}}, {}}, wantCapabilities: core.PeerCapabilities{OpenStream: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				transport := newTransport(t, opts)
				conn := connect(t, transport)
				clientKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				for _, tags := range tt.messages {
					server.send(t, clientKey, notification, tags...)
				}
				readAll(t, conn)
				if info, capabilities := transport.ServerInfo(); info != tt.wantInfo || capabilities != tt.wantCapabilities {
					t.Errorf("ServerInfo returned %+v and %+v, want %+v and %+v", info, capabilities, tt.wantInfo, tt.wantCapabilities)
				}
			})
		})
	}
}
