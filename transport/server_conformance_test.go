package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// Tests of the server, ported from the TypeScript SDK. CONFORMANCE.md lists every case.

// openRequest returns a tools/call with this id and progress token, both in JSON. An
// empty token means none.
func openRequest(id, token string) string {
	meta := ""
	if token != "" {
		meta = `"_meta":{"progressToken":` + token + `},`
	}
	return `{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{` + meta + `"name":"slow"}}`
}

func answerTo(id string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"result":{}}`
}

func progressOf(token string) string {
	return `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":` + token + `,"progress":1}}`
}

// expectMessage fails unless the client receives content, and nothing else, with an e
// tag for request. A nil request means no e tag.
func (p *peer) expectMessage(t *testing.T, step, content string, request *nostr.Event) {
	t.Helper()
	want := nostr.Tags{{"p", p.pubKey.Hex()}}
	if request != nil {
		want = append(want, eTag(*request))
	}
	got := p.receive(t)
	if len(got) != 1 || got[0].Content != content || !reflect.DeepEqual(got[0].Tags, want) {
		t.Errorf("%s: received %v, want %s with the tags %v", step, got, content, want)
	}
}

func (p *peer) expectNothing(t *testing.T, step string) {
	t.Helper()
	if got := p.receive(t); len(got) != 0 {
		t.Errorf("%s: received %q, want nothing", step, contents(got))
	}
}

// src/transport/base-nostr-transport.test.ts: "NostrServerTransport accepts a hex string signer" and
// "NostrServerTransport accepts a NostrSigner instance"
func TestConformanceBaseTransport_ServerSigner(t *testing.T) {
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
				keys := signer.Generate()
				k, err := signer.New(t.Context(), keys.SecretHex, nil)
				if err != nil {
					t.Fatalf("signer.New: %v", err)
				}
				opts := serverOptions(t, pool)
				opts.Signer = tt.wrap(k)
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool)
				client.send(t, serverKey, toolCall(1, "echo", `{"message":"hi"}`))
				if reply := client.receiveOne(t); reply.PubKey.Hex() != keys.PubKeyHex {
					t.Errorf("the reply is signed by %s, want %s", reply.PubKey.Hex(), keys.PubKeyHex)
				}
			})
		})
	}
}

// src/transport/nostr-server-transport.test.ts: "should allow connection for allowed public keys"
//
// src/transport/nostr-server-transport.auth.test.ts: "should reject method calls from disallowed public
// keys", "should receive error from public server if unauthorized" and "should create session for
// authorized client on first message"
func TestConformanceServer_Allowed(t *testing.T) {
	tests := []struct {
		name      string
		listed    bool // the client is on the allowlist
		announced bool // public server
		wantErr   string
	}{
		{name: "allowed", listed: true},
		{name: "allowed on a public server", listed: true, announced: true},
		{name: "not allowed", wantErr: "no response from the server"},
		{name: "not allowed on a public server", announced: true, wantErr: "Unauthorized"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				clientOpts := testOptions(t, pool, nostr.ZeroPK)
				clientKey, err := clientOpts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				opts := serverOptions(t, pool)
				opts.Announced = tt.announced
				opts.Allowed = []nostr.PubKey{nostr.Generate().Public()}
				if tt.listed {
					opts.Allowed = append(opts.Allowed, clientKey)
				}
				server, serverKey := startServer(t, opts)
				clientOpts.ServerPubKey = serverKey

				client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
				session, err := client.Connect(t.Context(), newTransport(t, clientOpts), &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Errorf("Connect error = %v, want %q", err, tt.wantErr)
					}
					if open := server.openSessions(); open != 0 {
						t.Errorf("%d sessions are open, want none", open)
					}
					return
				}
				if err != nil {
					t.Fatalf("Connect: %v", err)
				}
				defer session.Close()
				if server.connection(clientKey) == nil || server.openSessions() != 1 {
					t.Errorf("%d sessions are open, want only the client's", server.openSessions())
				}
				if _, err := session.ListTools(t.Context(), nil); err != nil {
					t.Errorf("ListTools: %v", err)
				}
			})
		})
	}
}

// src/transport/nostr-server-transport.test.ts: "should include common tags in initialize response" and
// "should include support_encryption_ephemeral tag in initialize response when giftWrapMode is EPHEMERAL"
func TestConformanceServer_CommonTags(t *testing.T) {
	tests := []struct {
		name     string
		info     ServerInfo
		wrapMode core.GiftWrapMode
		arrives  int // the form of the client's messages
		want     nostr.Tags
	}{
		{
			name: "all common tags",
			info: ServerInfo{
				Name:    "Test Server",
				About:   "A test server for CTXVM",
				Website: "http://localhost",
				Picture: "http://localhost/logo.png",
			},
			wrapMode: core.GiftWrapOptional,
			arrives:  plaintext,
			want: nostr.Tags{
				{"name", "Test Server"},
				{"about", "A test server for CTXVM"},
				{"website", "http://localhost"},
				{"picture", "http://localhost/logo.png"},
				{"support_encryption"},
				{"support_encryption_ephemeral"},
			},
		},
		{
			name:     "ephemeral gift wraps",
			info:     ServerInfo{Name: "Test Server"},
			wrapMode: core.GiftWrapEphemeral,
			arrives:  ephemeral,
			want:     nostr.Tags{{"name", "Test Server"}, {"support_encryption"}, {"support_encryption_ephemeral"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Encryption, opts.GiftWrap = core.EncryptionOptional, tt.wrapMode
				opts.Info = tt.info
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool)
				request := client.sendSealed(t, serverKey, tt.arrives, initialize)

				reply, _ := client.open(t, client.receiveOne(t))
				want := append(nostr.Tags{{"p", client.pubKey.Hex()}, eTag(request)}, tt.want...)
				if !strings.Contains(reply.Content, `"protocolVersion"`) || !reflect.DeepEqual(reply.Tags, want) {
					t.Errorf("received %s with the tags %v, want an initialize result with %v", reply.Content, reply.Tags, want)
				}
			})
		})
	}
}

// src/transport/nostr-server-transport.test.ts: "should send correlated notifications (with e tag) via
// sendNotification()"
func TestConformanceServer_CorrelatedNotification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)
		request := client.send(t, serverKey, openRequest(`1`, `"token"`))
		write(t, <-conns, progressOf(`"token"`))
		client.expectMessage(t, "progress", progressOf(`"token"`), &request)
	})
}

// src/transport/nostr-server-transport.test.ts: "should not inject request event id when request event
// injection is disabled"
func TestConformanceServer_NothingInjected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)
		want := []string{openRequest(`1`, ``), openRequest(`2`, `"token"`)}
		for _, content := range want {
			client.send(t, serverKey, content)
		}
		if got := readAll(t, <-conns); !slices.Equal(got, want) {
			t.Errorf("the MCP side received %q, want %q", got, want)
		}
	})
}

// slowPool takes a second to publish an event, and counts the messages.
type slowPool struct {
	relay.Pool
	published atomic.Int32
}

func (p *slowPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if evt.Kind == core.KindMessage {
		p.published.Add(1)
	}
	time.Sleep(time.Second)
	return p.Pool.Publish(ctx, urls, evt)
}

// src/transport/nostr-server-transport.dedup-response.test.ts: "publishes at most once when send() is
// called concurrently with the same response id"
func TestConformanceResponses_SentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		pool := &slowPool{Pool: relays}
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, relays)
		client.send(t, serverKey, openRequest(`123`, ``))
		conn := <-conns

		response := decode(t, answerTo(`123`))
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- conn.Write(t.Context(), response) }()
		}
		first, second := <-errs, <-errs
		if (first == nil) == (second == nil) {
			t.Errorf("the two Writes returned %v and %v, want one error", first, second)
		}
		if n := pool.published.Load(); n != 1 {
			t.Errorf("published the response %d times, want once", n)
		}
	})
}

// src/transport/nostr-server-transport.dedup-response.test.ts: "re-registers the route when response
// publish fails so a retry can succeed"
//
// TestConformanceEncryption_RetryKeepsWrapKind has the same for an encrypted request.
func TestConformanceResponses_RetryAfterFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		pool := &flakyPool{Pool: relays, down: true}
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, relays)
		request := client.send(t, serverKey, openRequest(`123`, `"token-1"`))
		conn := <-conns

		response := decode(t, answerTo(`123`))
		if err := conn.Write(t.Context(), response); !errors.Is(err, errRejected) {
			t.Fatalf("Write error = %v while the relay is down, want errRejected", err)
		}
		pool.down = false
		write(t, conn, progressOf(`"token-1"`))
		client.expectMessage(t, "progress before the retry", progressOf(`"token-1"`), &request)

		if err := conn.Write(t.Context(), response); err != nil {
			t.Errorf("Write again: %v", err)
		}
		client.expectMessage(t, "retry", answerTo(`123`), &request)
		if err := conn.Write(t.Context(), response); !errors.Is(err, errRejected) {
			t.Errorf("Write error = %v after the response was sent, want errRejected", err)
		}
		write(t, conn, progressOf(`"token-1"`))
		client.expectMessage(t, "progress after the retry", progressOf(`"token-1"`), nil)
	})
}

// src/transport/nostr-server/outbound-response-router.test.ts: "restores the client request id the
// coordinator rewrote to the event id"
//
// We only rewrite an id that the client is using already, for example because two programs share a key.
func TestConformanceResponses_RestoresID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)
		first := client.send(t, serverKey, openRequest(`42`, `"first"`))
		second := client.send(t, serverKey, openRequest(`42`, `"second"`))
		conn := <-conns
		rewritten := fmt.Sprintf("%q", second.ID.Hex())
		if got, want := readAll(t, conn), []string{openRequest(`42`, `"first"`), openRequest(rewritten, `"second"`)}; !slices.Equal(got, want) {
			t.Fatalf("the MCP side received %q, want %q", got, want)
		}

		answer := decode(t, answerTo(rewritten))
		if err := conn.Write(t.Context(), answer); err != nil {
			t.Fatalf("Write: %v", err)
		}
		client.expectMessage(t, "second request", answerTo(`42`), &second)
		if id := fmt.Sprintf("%q", core.RequestID(answer).Raw()); id != rewritten {
			t.Errorf("Write changed the id of the caller's response to %s", id)
		}
		write(t, conn, answerTo(`42`))
		client.expectMessage(t, "first request", answerTo(`42`), &first)
	})
}

// src/transport/nostr-server-transport.dedup-response.test.ts: "processes an unencrypted request only once
// when several relays deliver it", "does not let a bad-signature copy suppress the genuine unencrypted
// request" and "still processes distinct unencrypted requests with identical payloads"
//
// src/transport/nostr-transport-deduplication.test.ts: "server & client: quiet-period wall-clock advance
// (>2 hours) does not expire retained events", "server & client: skewed-clock events (>30 minutes behind
// watermark) are still accepted", "server & client: invalid-signature events neither advance watermark nor
// enter dedup cache" and "server: a valid future-dated event keeps earlier IDs remembered and replays
// suppressed"
func TestConformanceDeduplication_Server(t *testing.T) {
	type delivery struct {
		createdAt time.Duration // relative to the start; the same time is the same event
		forged    bool          // the signature is wrong
		wait      time.Duration // before the delivery
	}
	const year = 365 * 24 * time.Hour
	tests := []struct {
		name       string
		deliveries []delivery // all have the same content
		answered   []int
	}{
		{name: "several relays", deliveries: []delivery{{}, {}, {}}, answered: []int{0}},
		{name: "bad signature first", deliveries: []delivery{{forged: true}, {}}, answered: []int{1}},
		{name: "identical content in another event", deliveries: []delivery{{}, {createdAt: time.Second}}, answered: []int{0, 1}},
		{name: "duplicate after a quiet period", deliveries: []delivery{{}, {wait: 3 * time.Hour}}, answered: []int{0}},
		{name: "skewed clock", deliveries: []delivery{{}, {createdAt: -40 * time.Minute}}, answered: []int{0, 1}},
		{name: "forged event from the future", deliveries: []delivery{{}, {createdAt: year, forged: true}, {}}, answered: []int{0}},
		{name: "event from the future", deliveries: []delivery{{}, {createdAt: year}, {}, {}}, answered: []int{0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				relays := memrelay.New()
				client := newPeer(t, relays)
				pool := feedPool{Pool: relays, feed: make(chan nostr.Event)}
				_, serverKey := startServer(t, serverOptions(t, pool))
				start := time.Now()
				var answered []int
				for i, d := range tt.deliveries {
					time.Sleep(d.wait)
					template := core.NewMessageTemplate(serverKey.Hex(), toolCall(1, "echo", `{"message":"hi"}`))
					template.CreatedAt = start.Add(d.createdAt).Unix()
					evt, err := signer.Sign(t.Context(), client.signer, template)
					if err != nil {
						t.Fatalf("Sign: %v", err)
					}
					if d.forged {
						evt.Sig = [64]byte{}
					}
					pool.feed <- evt
					for _, reply := range client.receive(t) {
						if reply.Content != toolResult(1, "hi") || !reflect.DeepEqual(reply.Tags[1], nostr.Tag(eTag(evt))) {
							t.Errorf("delivery %d was answered with %v", i, reply)
						}
						answered = append(answered, i)
					}
				}
				if !slices.Equal(answered, tt.answered) {
					t.Errorf("answered the deliveries %v, want %v", answered, tt.answered)
				}
			})
		})
	}
}

// src/transport/nostr-server/session-store.test.ts: "should create and retrieve sessions", "should mark
// sessions as initialized" and "should remove sessions"
func TestConformanceSessions_Lifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.IdleTimeout = time.Minute
		var handshakes atomic.Int32
		opts.MCPServer = mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, &mcp.ServerOptions{
			InitializedHandler: func(context.Context, *mcp.InitializedRequest) { handshakes.Add(1) },
		})
		server, serverKey := startServer(t, opts)
		client := newPeer(t, pool)

		client.send(t, serverKey, initialize)
		client.receiveOne(t)
		conn := server.connection(client.pubKey)
		if conn == nil {
			t.Fatal("the first message did not open a session")
		}
		if handshakes.Load() != 0 {
			t.Error("the session is initialized before the client said so")
		}
		client.send(t, serverKey, initialized)
		client.send(t, serverKey, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
		if reply := client.receiveOne(t); reply.Content != `{"jsonrpc":"2.0","id":2,"result":{}}` {
			t.Errorf("the session answered a ping with %s", reply.Content)
		}
		if handshakes.Load() != 1 {
			t.Errorf("the session was initialized %d times, want once", handshakes.Load())
		}
		if server.connection(client.pubKey) != conn {
			t.Error("a later message did not use the same session")
		}

		time.Sleep(2 * opts.IdleTimeout)
		if server.connection(client.pubKey) != nil || server.openSessions() != 0 {
			t.Error("the idle session was not removed")
		}
	})
}

// TypeScript keeps the sessions in an LruCache. These cases say which session has to go when a server is
// full.
//
// src/core/utils/lru-cache.test.ts: "starts empty, retrieves inserted values and missing keys", "preserves
// entries at capacity and evicts the oldest when exceeded", "get makes an entry most recently used before
// eviction", "updating a key replaces its value without growing or evicting", "updating a key makes it most
// recently used before eviction", "delete reports removal and updates size without calling onEvict" and
// "entries iterates from least to most recently used without reordering"
func TestConformanceSessions_Eviction(t *testing.T) {
	const (
		use       = "use"       // send a request; opens a session if there is none
		start     = "start"     // send a request that is not answered during the test
		handshake = "handshake" // replace the session
		end       = "end"       // the MCP side closes the session
	)
	type step struct {
		client string
		action string
		want   string // the clients that have a session afterwards
	}
	tests := []struct {
		name  string
		max   int
		steps []step
	}{
		{name: "the oldest goes", max: 2, steps: []step{{"a", use, "a"}, {"b", use, "ab"}, {"c", use, "bc"}, {"a", use, "ac"}}},
		{name: "a used session stays", max: 2, steps: []step{{"a", use, "a"}, {"b", use, "ab"}, {"a", use, "ab"}, {"c", use, "ac"}}},
		{name: "a handshake evicts nobody", max: 2, steps: []step{{"a", use, "a"}, {"b", use, "ab"}, {"a", handshake, "ab"}, {"b", handshake, "ab"}}},
		{name: "a handshake during a request evicts nobody", max: 2, steps: []step{{"a", use, "a"}, {"b", start, "ab"}, {"b", handshake, "ab"}, {"b", handshake, "ab"}}},
		{name: "a handshake counts as use", max: 2, steps: []step{{"a", use, "a"}, {"b", use, "ab"}, {"a", handshake, "ab"}, {"c", use, "ac"}}},
		{name: "a closed session leaves its place", max: 2, steps: []step{{"a", use, "a"}, {"b", use, "ab"}, {"b", end, "a"}, {"c", use, "ac"}}},
		{name: "in order of use", max: 3, steps: []step{
			{"a", use, "a"}, {"b", use, "ab"}, {"c", use, "abc"}, {"a", use, "abc"}, {"b", handshake, "abc"},
			{"d", use, "abd"}, {"e", use, "bde"}, {"f", use, "def"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.MaxSessions = tt.max
				server, serverKey := startServer(t, opts)
				clients := make(map[string]*peer)
				for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
					clients[name] = newPeer(t, pool)
				}
				if open := server.openSessions(); open != 0 {
					t.Fatalf("a new server has %d sessions", open)
				}
				for i, step := range tt.steps {
					client := clients[step.client]
					switch step.action {
					case use:
						client.send(t, serverKey, toolCall(i, "echo", `{"message":"hi"}`))
						client.receiveOne(t)
					case start:
						client.send(t, serverKey, toolCall(i, "wait", `{"seconds":3600}`))
						client.expectNothing(t, "start")
					case handshake:
						client.send(t, serverKey, initialize)
						client.receiveOne(t)
					case end:
						server.connection(client.pubKey).Close()
						synctest.Wait()
					}
					var open string
					for _, name := range slices.Sorted(maps.Keys(clients)) {
						if server.connection(clients[name].pubKey) != nil {
							open += name
						}
					}
					if open != step.want || server.openSessions() > tt.max {
						t.Errorf("step %d, %s %s: %q have a session and %d connections are open, want %q and at most %d",
							i, step.client, step.action, open, server.openSessions(), step.want, tt.max)
					}
				}
			})
		})
	}
}

// src/transport/nostr-server/session-store.test.ts: "should iterate over all sessions"
//
// src/transport/nostr-server/outbound-notification-broadcaster.test.ts: "continues to broadcast unrelated
// notifications to initialized sessions"
func TestConformanceSessions_NotifiesEveryClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		_, serverKey := startServer(t, opts)
		clients := []*peer{newPeer(t, pool), newPeer(t, pool)}
		for _, client := range clients {
			client.send(t, serverKey, initialize)
			client.receiveOne(t)
			client.send(t, serverKey, initialized)
		}
		synctest.Wait()

		opts.MCPServer.AddTool(&mcp.Tool{Name: "new", InputSchema: map[string]any{"type": "object"}}, nil)
		for i, client := range clients {
			if got := client.receiveOne(t); !strings.Contains(got.Content, `"notifications/tools/list_changed"`) {
				t.Errorf("client %d received %s", i, got.Content)
			}
		}
	})
}

// src/transport/nostr-server/correlation-store.test.ts: "registers a route with all fields", "registers a
// route without progress token", "registers progress token mapping", "scopes identical progress tokens by
// client pubkey", "returns correct event id for token", "handles multiple clients with multiple routes" and
// "maintains consistency through mixed operations"
func TestConformanceServerCorrelation_Routes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		first, second := newPeer(t, pool), newPeer(t, pool)
		first1 := first.send(t, serverKey, openRequest(`1`, `"shared"`))
		firstConn := <-conns
		firstTwo := first.send(t, serverKey, openRequest(`"two"`, `"other"`))
		first3 := first.send(t, serverKey, openRequest(`3`, ``))
		second1 := second.send(t, serverKey, openRequest(`1`, `"shared"`))
		secondConn := <-conns

		steps := []struct {
			name    string
			conn    mcp.Connection
			content string
			to      *peer
			answers nostr.Event
		}{
			{"shared token, first client", firstConn, progressOf(`"shared"`), first, first1},
			{"shared token, second client", secondConn, progressOf(`"shared"`), second, second1},
			{"another token", firstConn, progressOf(`"other"`), first, firstTwo},
			{"answer without a token", firstConn, answerTo(`3`), first, first3},
			{"answer to the second client", secondConn, answerTo(`1`), second, second1},
			{"shared token, one request left", firstConn, progressOf(`"shared"`), first, first1},
			{"text id", firstConn, answerTo(`"two"`), first, firstTwo},
			{"shared token, other request answered", firstConn, progressOf(`"shared"`), first, first1},
			{"last answer", firstConn, answerTo(`1`), first, first1},
		}
		for _, step := range steps {
			if err := step.conn.Write(t.Context(), decode(t, step.content)); err != nil {
				t.Errorf("%s: Write: %v", step.name, err)
			}
			step.to.expectMessage(t, step.name, step.content, &step.answers)
			for _, other := range []*peer{first, second} {
				if other != step.to {
					other.expectNothing(t, step.name)
				}
			}
		}
	})
}

// src/transport/nostr-server/correlation-store.test.ts: "returns undefined for unknown event id", "returns
// and removes the route atomically" and "returns undefined for unknown token"
//
// src/transport/nostr-server/outbound-response-router.test.ts: "still errors when neither route nor snapshot
// exists"
func TestConformanceServerCorrelation_AnswersOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client := newPeer(t, pool)
		request := client.send(t, serverKey, openRequest(`1`, `"token"`))
		conn := <-conns

		steps := []struct {
			name    string
			content string
			wantErr bool
			answers *nostr.Event
		}{
			{name: "unknown id", content: answerTo(`2`), wantErr: true},
			{name: "unknown token", content: progressOf(`"unknown"`)},
			{name: "answer", content: answerTo(`1`), answers: &request},
			{name: "second answer", content: answerTo(`1`), wantErr: true},
			{name: "token of an answered request", content: progressOf(`"token"`)},
		}
		for _, step := range steps {
			err := conn.Write(t.Context(), decode(t, step.content))
			if step.wantErr {
				if !errors.Is(err, errRejected) {
					t.Errorf("%s: Write error = %v, want errRejected", step.name, err)
				}
				client.expectNothing(t, step.name)
				continue
			}
			if err != nil {
				t.Errorf("%s: Write: %v", step.name, err)
			}
			client.expectMessage(t, step.name, step.content, step.answers)
		}
	})
}

// src/transport/nostr-server/correlation-store.test.ts: "handles route replacement with same progress token"
func TestConformanceServerCorrelation_RepeatedToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		_, serverKey, conns := openConn(t, pool)
		client, other := newPeer(t, pool), newPeer(t, pool)
		var newest nostr.Event
		for id := range 5 {
			newest = client.send(t, serverKey, openRequest(fmt.Sprint(id), `"token"`))
		}
		conn := <-conns
		other.send(t, serverKey, openRequest(`1`, ``))
		otherConn := <-conns

		write(t, conn, progressOf(`"token"`))
		client.expectMessage(t, "the client's token", progressOf(`"token"`), &newest)
		write(t, otherConn, progressOf(`"token"`))
		other.expectMessage(t, "a token of another client", progressOf(`"token"`), nil)
	})
}

// src/transport/nostr-server/correlation-store.test.ts: "removes all routes for a client", "cleans up
// progress tokens for all removed routes", "removes all routes" and "removes all progress tokens"
//
// src/transport/nostr-server/session-store.test.ts: "should clear all sessions"
//
// src/transport/nostr-server/outbound-response-router.test.ts: "does not send when the client has no active
// session"
//
// src/core/utils/lru-cache.test.ts: "onEvict receives the evicted key and its current value once"
func TestConformanceServerCorrelation_ClosedSession(t *testing.T) {
	tests := []struct {
		name  string
		stops bool // the whole server stops; otherwise a third client takes the first one's place
	}{
		{name: "evicted"},
		{name: "server stopped", stops: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				conns := make(chan mcp.Connection, 3)
				opts := serverOptions(t, pool)
				opts.MaxSessions = 2
				opts.OnSession = func(ctx context.Context, _ nostr.PubKey, transport mcp.Transport, _ bool) error {
					conn, err := transport.Connect(ctx)
					conns <- conn
					return err
				}
				serverKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				server, err := NewServer(opts)
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan error, 1)
				go func() { ended <- server.Run(ctx) }()
				synctest.Wait() // until Run has subscribed

				first, second := newPeer(t, pool), newPeer(t, pool)
				first.send(t, serverKey, openRequest(`1`, `"one"`))
				first.send(t, serverKey, openRequest(`2`, `"two"`))
				firstConn := <-conns
				time.Sleep(time.Second)
				request := second.send(t, serverKey, openRequest(`1`, `"one"`))
				secondConn := <-conns

				if tt.stops {
					stop()
				} else {
					newPeer(t, pool).send(t, serverKey, openRequest(`1`, ``))
				}
				synctest.Wait()
				for _, content := range []string{answerTo(`1`), answerTo(`2`), progressOf(`"one"`), progressOf(`"two"`)} {
					if err := firstConn.Write(t.Context(), decode(t, content)); !errors.Is(err, mcp.ErrConnectionClosed) {
						t.Errorf("Write(%s) error = %v, want ErrConnectionClosed", content, err)
					}
				}
				first.expectNothing(t, "first client")

				err = secondConn.Write(t.Context(), decode(t, answerTo(`1`)))
				if tt.stops {
					if !errors.Is(err, mcp.ErrConnectionClosed) || server.openSessions() != 0 {
						t.Errorf("after the server stopped, Write error = %v and %d sessions are open", err, server.openSessions())
					}
					second.expectNothing(t, "second client")
				} else {
					second.expectMessage(t, "second client", answerTo(`1`), &request)
				}
				stop()
				if err := <-ended; err != nil {
					t.Errorf("Run: %v", err)
				}
			})
		})
	}
}

// published returns the events by author that the relay at url has.
func published(t *testing.T, pool relay.Pool, url string, author nostr.PubKey) []nostr.Event {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := pool.Subscribe(ctx, []string{url}, nostr.Filter{Authors: []nostr.PubKey{author}})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	watcher := &peer{events: events}
	return watcher.receive(t)
}

// src/transport/nostr-server-transport.test.ts: "should publish a server announcement event when
// isPublicServer is true", "should include all server metadata tags in announcement events" and "should
// include only name tag when serverInfo is minimal and encryption disabled"
func TestConformanceServer_Announcement(t *testing.T) {
	tests := []struct {
		name       string
		info       core.ServerInfo
		encryption core.EncryptionMode
		want       nostr.Tags
	}{
		{
			name: "all tags",
			info: core.ServerInfo{Name: "Test Server", About: "A test server for CTXVM", Website: "http://localhost", Picture: "http://localhost/logo.png"},
			want: nostr.Tags{
				{"name", "Test Server"}, {"about", "A test server for CTXVM"}, {"website", "http://localhost"}, {"picture", "http://localhost/logo.png"},
				{"support_encryption"}, {"support_encryption_ephemeral"},
			},
		},
		{
			name:       "only a name",
			info:       core.ServerInfo{Name: "Minimal Server"},
			encryption: core.EncryptionDisabled,
			want:       nostr.Tags{{"name", "Minimal Server"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Announced, opts.Info, opts.Encryption = true, tt.info, tt.encryption
				_, serverKey := startServer(t, opts)

				found := 0
				for _, evt := range published(t, pool, testURLs[0], serverKey) {
					if evt.Kind != core.KindServerAnnouncement {
						continue
					}
					found++
					if !reflect.DeepEqual(evt.Tags, tt.want) {
						t.Errorf("the announcement has the tags %v, want %v", evt.Tags, tt.want)
					}
					var result mcp.InitializeResult
					if err := json.Unmarshal([]byte(evt.Content), &result); err != nil {
						t.Fatalf("parsing %s: %v", evt.Content, err)
					}
					if result.ServerInfo == nil || result.ServerInfo.Name != "test-server" || result.ProtocolVersion == "" {
						t.Errorf("the announcement is %s, want the answer to initialize", evt.Content)
					}
				}
				if found != 1 {
					t.Errorf("the relay has %d announcements, want 1", found)
				}
			})
		})
	}
}

// src/transport/nostr-server-transport.test.ts: "should publish relay list metadata by default for public
// servers", "should publish relay list metadata by default for private servers", "should publish profile
// metadata when configured even if server is not announced", "should not publish relay list metadata when
// publishRelayList is false" and "should publish discoverability metadata to bootstrap relays without
// advertising them in kind 10002"
//
// src/transport/nostr-server/announcement-manager.test.ts: "skips publication when option is false"
func TestConformanceServer_Metadata(t *testing.T) {
	const (
		bootstrap = "ws://bootstrap"

		profile      = `0 [] {"about":"Publishes kind 0 without public announcements","lud16":"tips@example.com","name":"Private Profile Server"}`
		relayList    = "10002 [[r ws://test]]"
		announcement = "11316 []"
		tools        = "11317 []"
	)
	withProfile := func(opts *ServerOptions) {
		opts.Profile = map[string]any{
			"name": "Private Profile Server", "about": "Publishes kind 0 without public announcements", "lud16": "tips@example.com",
		}
	}
	tests := []struct {
		name          string
		change        func(*ServerOptions)
		want          []string // kind and tags of each event on the server's relay, and the content of a profile
		wantBootstrap []string // the same for the bootstrap relay
	}{
		{name: "announced", change: func(opts *ServerOptions) { opts.Announced = true }, want: []string{relayList, announcement, tools}},
		{name: "not announced", change: func(*ServerOptions) {}, want: []string{relayList}},
		{name: "profile", change: withProfile, want: []string{profile, relayList}},
		{name: "empty profile", change: func(opts *ServerOptions) { opts.Profile = map[string]any{} }, want: []string{relayList}},
		{name: "no relay list", change: func(opts *ServerOptions) { opts.Announced, opts.NoRelayList = true, true }, want: []string{announcement, tools}},
		{
			name: "bootstrap relay",
			change: func(opts *ServerOptions) {
				withProfile(opts)
				opts.Announced, opts.Bootstrap = true, []string{bootstrap}
			},
			want:          []string{profile, relayList, announcement, tools},
			wantBootstrap: []string{profile, relayList, announcement, tools},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				tt.change(&opts)
				_, serverKey := startServer(t, opts)

				for url, want := range map[string][]string{testURLs[0]: tt.want, bootstrap: tt.wantBootstrap} {
					var got []string
					for _, evt := range published(t, pool, url, serverKey) {
						text := fmt.Sprint(int(evt.Kind), " ", evt.Tags)
						if evt.Kind == core.KindProfile {
							text += " " + evt.Content
						}
						got = append(got, text)
					}
					slices.Sort(got) // the server publishes some of them at the same time
					if !slices.Equal(got, want) {
						t.Errorf("%s has %q, want %q", url, got, want)
					}
				}
			})
		})
	}
}
