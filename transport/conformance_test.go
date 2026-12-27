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
