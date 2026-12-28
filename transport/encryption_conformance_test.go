package transport

import (
	"context"
	"encoding/binary"
	"fmt"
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

// Tests of encryption, ported from the TypeScript SDK. CONFORMANCE.md lists every case.

// observe returns a function with the messages that went over the relay since its last
// call: those to the server, and those to anyone else.
func observe(t *testing.T, pool relay.Pool, server nostr.PubKey) func() (toServer, toClient []nostr.Event) {
	t.Helper()
	all, err := pool.Subscribe(t.Context(), testURLs, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage, core.KindGiftWrap, core.KindEphemeralGiftWrap},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	observer := &peer{events: all}
	return func() (toServer, toClient []nostr.Event) {
		t.Helper()
		for _, evt := range observer.receive(t) {
			if evt.Tags.Find("p")[1] == server.Hex() {
				toServer = append(toServer, evt)
			} else {
				toClient = append(toClient, evt)
			}
		}
		return toServer, toClient
	}
}

func kindsOf(events []nostr.Event) []int {
	kinds := make([]int, len(events))
	for i, evt := range events {
		kinds[i] = int(evt.Kind)
	}
	return kinds
}

// Every client mode with every server mode: who can talk, and in which form.
//
// src/transport/nostr-transport-encryption.test.ts: "should connect successfully with OPTIONAL encryption
// on both ends", "should connect with REQUIRED (client) and OPTIONAL (server)", "should connect with
// OPTIONAL (client) and REQUIRED (server)", "should connect with REQUIRED on both ends", "should fail to
// connect if client requires encryption and server disables it", "should connect successfully if both
// client and server have encryption disabled", "should fail to connect if client encryption is disabled and
// server requires it", "should mirror the format of the request in EncryptionMode.OPTIONAL: client
// encryption is disabled" and "should mirror the format of the request in EncryptionMode.OPTIONAL: client
// encryption is required"
func TestConformanceEncryption_Modes(t *testing.T) {
	const (
		optional = core.EncryptionOptional
		required = core.EncryptionRequired
		disabled = core.EncryptionDisabled
	)
	tests := []struct {
		client, server core.EncryptionMode
		encrypted      bool // the form of every message
		talk           bool // false: the server ignores the client
	}{
		{client: optional, server: optional, encrypted: true, talk: true},
		{client: optional, server: required, encrypted: true, talk: true},
		{client: optional, server: disabled, encrypted: true, talk: false},
		{client: required, server: optional, encrypted: true, talk: true},
		{client: required, server: required, encrypted: true, talk: true},
		{client: required, server: disabled, encrypted: true, talk: false},
		{client: disabled, server: optional, encrypted: false, talk: true},
		{client: disabled, server: required, encrypted: false, talk: false},
		{client: disabled, server: disabled, encrypted: false, talk: true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("client %v, server %v", tt.client, tt.server), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				serverOpts := serverOptions(t, pool)
				serverOpts.Encryption = tt.server
				server, serverKey := startServer(t, serverOpts)
				observed := observe(t, pool, serverKey)

				clientOpts := testOptions(t, pool, serverKey)
				clientOpts.Encryption = tt.client
				client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
				session, err := client.Connect(t.Context(), newTransport(t, clientOpts), nil)
				if (err == nil) != tt.talk {
					t.Errorf("Connect error = %v, want them to talk: %v", err, tt.talk)
				}
				if err == nil {
					if got := callText(t, session, "echo", map[string]any{"message": "hi"}); got != "hi" {
						t.Errorf("echo = %q, want hi", got)
					}
					session.Close()
				}

				toServer, toClient := observed()
				for _, evt := range slices.Concat(toServer, toClient) {
					if encrypted := evt.Kind != core.KindMessage; encrypted != tt.encrypted {
						t.Errorf("an event has kind %d, want encrypted: %v", evt.Kind, tt.encrypted)
					}
				}
				if len(toServer) == 0 || (len(toClient) > 0) != tt.talk {
					t.Errorf("%d events went to the server and %d to the client, want them to talk: %v", len(toServer), len(toClient), tt.talk)
				}
				if open := server.openSessions(); open > 0 && !tt.talk {
					t.Error("the server opened a session for a client that it ignores")
				}
			})
		})
	}
}

// The gift wrap kinds of two requests without a handshake, and of their answers.
//
// src/transport/nostr-transport-encryption.test.ts: "client optional should use kind 21059 when server
// advertises support_encryption_ephemeral", "stateless client optional should switch to kind 21059 after
// first server response advertises support_encryption_ephemeral" and "server optional should switch first
// response to kind 21059 when client first request advertises support_encryption_ephemeral"
func TestConformanceEncryption_WrapKinds(t *testing.T) {
	tests := []struct {
		mode         core.GiftWrapMode // of both
		wantRequests []int
		wantAnswers  []int
	}{
		{mode: core.GiftWrapEphemeral, wantRequests: []int{ephemeral, ephemeral}, wantAnswers: []int{ephemeral, ephemeral}},
		{mode: core.GiftWrapOptional, wantRequests: []int{persistent, ephemeral}, wantAnswers: []int{ephemeral, ephemeral}},
	}
	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				serverOpts := serverOptions(t, pool)
				serverOpts.Encryption, serverOpts.GiftWrap = core.EncryptionOptional, tt.mode
				_, serverKey := startServer(t, serverOpts)
				observed := observe(t, pool, serverKey)

				clientOpts := testOptions(t, pool, serverKey)
				clientOpts.Encryption, clientOpts.GiftWrap = core.EncryptionRequired, tt.mode
				conn := connect(t, newTransport(t, clientOpts))
				for i := range 2 {
					write(t, conn, toolCall(i, "echo", `{"message":"hi"}`))
					if got := readAll(t, conn); !slices.Equal(got, []string{toolResult(i, "hi")}) {
						t.Errorf("request %d: read %q, want its answer", i, got)
					}
				}

				toServer, toClient := observed()
				if got := kindsOf(toServer); !slices.Equal(got, tt.wantRequests) {
					t.Errorf("the requests have the kinds %v, want %v", got, tt.wantRequests)
				}
				if got := kindsOf(toClient); !slices.Equal(got, tt.wantAnswers) {
					t.Errorf("the answers have the kinds %v, want %v", got, tt.wantAnswers)
				}
			})
		})
	}
}

// The form of an answer from a server that knows only the request, because there is no
// session. TestServerWrapKind has the same for the messages of a session.
//
// src/transport/capability-negotiator.test.ts: "returns undefined for unencrypted replies regardless of
// policy", "pins the wrap kind under EPHEMERAL and PERSISTENT policies" and "mirrors the request wrap kind
// under OPTIONAL policy"
//
// src/transport/nostr-server/outbound-response-router.test.ts: "mirrors the wrap kind recorded for the
// request event"
func TestConformanceEncryption_MirrorsWrapKind(t *testing.T) {
	tests := []struct {
		mode          core.GiftWrapMode
		arrives, want int
	}{
		{core.GiftWrapOptional, plaintext, plaintext},
		{core.GiftWrapEphemeral, plaintext, plaintext},
		{core.GiftWrapPersistent, plaintext, plaintext},
		{core.GiftWrapEphemeral, persistent, ephemeral},
		{core.GiftWrapPersistent, ephemeral, persistent},
		{core.GiftWrapOptional, persistent, persistent},
		{core.GiftWrapOptional, ephemeral, ephemeral},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%v, %s", tt.mode, formName(tt.arrives)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Encryption, opts.GiftWrap = core.EncryptionOptional, tt.mode
				opts.Announced, opts.Allowed = true, []nostr.PubKey{nostr.Generate().Public()}
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool)
				request := client.sendSealed(t, serverKey, tt.arrives, toolCall(1, "echo", `{"message":"hi"}`))
				client.expectSealed(t, "refusal", refused(1, "Unauthorized"), tt.want, &request)
			})
		})
	}
}

// src/transport/nostr-server/outbound-response-router.test.ts: "re-registers the route with its request event
// when the send fails"
//
// The answer keeps the form of its request, even if the client has sent another form in the meantime.
func TestConformanceEncryption_RetryKeepsWrapKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		pool := &flakyPool{Pool: relays}
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionOptional
		_, serverKey, conns := openConnWith(t, opts)
		client := newPeer(t, relays)
		client.sendSealed(t, serverKey, persistent, openRequest(`1`, ``))
		conn := <-conns
		write(t, conn, answerTo(`1`)) // has the common tags, which the next answers then do not have
		client.receiveOne(t)

		request := client.sendSealed(t, serverKey, ephemeral, openRequest(`2`, ``))
		synctest.Wait()
		pool.down = true
		if err := conn.Write(t.Context(), decode(t, answerTo(`2`))); err == nil {
			t.Fatal("Write worked while the relay is down")
		}
		pool.down = false
		client.sendSealed(t, serverKey, plaintext, notification)
		synctest.Wait()
		write(t, conn, answerTo(`2`))
		client.expectSealed(t, "retry", answerTo(`2`), ephemeral, &request)
	})
}

// Relays store gift wraps of kind 1059. A client that only sends the other kind, without saying what it
// supports, never gets one of those, whatever the server sends.
//
// src/transport/wrap-kind-mirror.e2e.test.ts: "every server outbound form mirrors the ephemeral request wrap"
func TestConformanceEncryption_NothingStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		client, stranger := newPeer(t, pool), newPeer(t, pool)
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionOptional
		opts.Announced, opts.Allowed = true, []nostr.PubKey{client.pubKey}
		finish := make(chan struct{})
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "slow"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			progress := &mcp.ProgressNotificationParams{ProgressToken: req.Params.GetProgressToken(), Progress: 1}
			if err := req.Session.NotifyProgress(ctx, progress); err != nil {
				t.Errorf("NotifyProgress: %v", err)
			}
			<-finish
			return nil, nil, nil
		})
		_, serverKey := startServer(t, opts)

		// expect fails unless exactly one message with this text arrives, in an ephemeral gift wrap.
		expect := func(to *peer, step, text string) {
			t.Helper()
			evt, wrapKind := to.open(t, to.receiveOne(t))
			if !strings.Contains(evt.Content, text) || wrapKind != ephemeral {
				t.Errorf("%s: received %s as %s, want %s in it, as %s", step, evt.Content, formName(wrapKind), text, formName(ephemeral))
			}
		}
		client.sendSealed(t, serverKey, ephemeral, initialize)
		expect(client, "handshake", `"protocolVersion"`)
		client.sendSealed(t, serverKey, ephemeral, initialized)
		client.sendSealed(t, serverKey, ephemeral, openRequest(`1`, `"token"`))
		expect(client, "progress", `"notifications/progress"`)
		mcp.AddTool(opts.MCPServer, &mcp.Tool{Name: "new"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		})
		expect(client, "notification for every client", `"notifications/tools/list_changed"`)
		close(finish)
		expect(client, "answer", `"result"`)
		stranger.sendSealed(t, serverKey, ephemeral, initialize)
		expect(stranger, "refusal", `"Unauthorized"`)
	})
}

// A message counts only if the client in it signed it, and a forged copy does not get
// the real one dropped, or answered twice.
//
// src/transport/nostr-server-transport.inner-event-verification.test.ts: "rejects a decrypted inner event
// with an invalid signature" and "accepts a decrypted inner event with a valid signature"
//
// src/transport/nostr-server-transport.dedup-response.test.ts: "accepts ephemeral gift wrap envelopes
// (21059) when encryption is required"
//
// src/transport/nostr-transport-deduplication.test.ts: "server & client: invalid-signature events neither
// advance watermark nor enter dedup cache"
func TestConformanceInnerEvent_Signature(t *testing.T) {
	const forged, genuine = true, false
	tests := []struct {
		name       string
		deliveries []bool // copies of one message, each in its own gift wrap
		answered   []int
	}{
		{name: "forged", deliveries: []bool{forged}},
		{name: "genuine", deliveries: []bool{genuine}, answered: []int{0}},
		{name: "forged copy first", deliveries: []bool{forged, genuine}, answered: []int{1}},
		{name: "forged copy later", deliveries: []bool{genuine, forged, genuine}, answered: []int{0}},
	}
	for _, tt := range tests {
		for _, wrapKind := range []int{persistent, ephemeral} {
			t.Run(fmt.Sprintf("%s, %s", tt.name, formName(wrapKind)), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					pool := memrelay.New()
					client := newPeer(t, pool)
					opts := serverOptions(t, pool)
					opts.Encryption = core.EncryptionRequired
					opts.Allowed = []nostr.PubKey{client.pubKey}
					server, serverKey := startServer(t, opts)
					message := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "echo", `{"message":"hi"}`))

					var answered []int
					for i, isForged := range tt.deliveries {
						evt := message
						if isForged {
							evt.Sig = [64]byte{}
						}
						publish(t, pool, sealed(t, evt, serverKey, wrapKind))
						for range client.receive(t) {
							answered = append(answered, i)
						}
					}
					if !slices.Equal(answered, tt.answered) {
						t.Errorf("answered the deliveries %v, want %v", answered, tt.answered)
					}
					if open := server.openSessions() > 0; open != (len(tt.answered) > 0) {
						t.Errorf("the server has a session: %v, want it only for a genuine message", open)
					}
				})
			})
		}
	}
}

// countingKeyer counts how often it decrypts.
type countingKeyer struct {
	nostr.Keyer
	decrypted atomic.Int32
}

func (k *countingKeyer) Decrypt(ctx context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	k.decrypted.Add(1)
	return k.Keyer.Decrypt(ctx, ciphertext, sender)
}

// A message counts once, however many wraps and copies of it arrive. A copy of the
// same wrap is not even decrypted.
//
// src/transport/nostr-transport-deduplication.test.ts: "client: decrypts only once for duplicate gift-wrap
// deliveries", "client: decrypts ephemeral gift wrap kind as well", "client: processes a decrypted inner
// event only once even if delivered in multiple gift-wrap envelopes", "server: decrypts only once for
// duplicate gift-wrap deliveries" and "server: decrypts ephemeral gift wrap kind as well"
//
// src/transport/nostr-server-transport.dedup-response.test.ts: "processes a decrypted inner request only
// once even if delivered in multiple gift-wrap envelopes"
func TestConformanceDeduplication_GiftWraps(t *testing.T) {
	type wrapFunc func(evt nostr.Event, wrapKind int) nostr.Event
	tests := []struct {
		name string
		mode core.EncryptionMode
		// deliver returns the events to deliver, given two messages.
		deliver       func(wrap wrapFunc, one, two nostr.Event) []nostr.Event
		wantDecrypted int32
		wantMessages  int
	}{
		{
			name: "one wrap twice",
			mode: core.EncryptionRequired,
			deliver: func(wrap wrapFunc, one, _ nostr.Event) []nostr.Event {
				wrapped := wrap(one, persistent)
				return []nostr.Event{wrapped, wrapped}
			},
			wantDecrypted: 1, wantMessages: 1,
		},
		{
			name: "one ephemeral wrap",
			mode: core.EncryptionRequired,
			deliver: func(wrap wrapFunc, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{wrap(one, ephemeral)}
			},
			wantDecrypted: 1, wantMessages: 1,
		},
		{
			name: "one message in two wraps",
			mode: core.EncryptionRequired,
			deliver: func(wrap wrapFunc, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{wrap(one, persistent), wrap(one, persistent)}
			},
			wantDecrypted: 2, wantMessages: 1,
		},
		{
			name: "one message in two kinds of wraps",
			mode: core.EncryptionRequired,
			deliver: func(wrap wrapFunc, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{wrap(one, persistent), wrap(one, ephemeral)}
			},
			wantDecrypted: 2, wantMessages: 1,
		},
		{
			name: "one message in plaintext and in a wrap",
			mode: core.EncryptionOptional,
			deliver: func(wrap wrapFunc, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{one, wrap(one, ephemeral)}
			},
			wantDecrypted: 1, wantMessages: 1,
		},
		{
			name: "two messages",
			mode: core.EncryptionRequired,
			deliver: func(wrap wrapFunc, one, two nostr.Event) []nostr.Event {
				return []nostr.Event{wrap(one, ephemeral), wrap(two, ephemeral)}
			},
			wantDecrypted: 2, wantMessages: 2,
		},
	}
	for _, tt := range tests {
		t.Run("server: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := feedPool{Pool: memrelay.New(), feed: make(chan nostr.Event)}
				opts := serverOptions(t, pool)
				key := &countingKeyer{Keyer: opts.Signer}
				opts.Signer, opts.Encryption = key, tt.mode
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool.Pool)
				var messages [2]nostr.Event
				for i := range messages {
					messages[i] = client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(i, "echo", `{"message":"hi"}`))
				}
				wrap := func(evt nostr.Event, wrapKind int) nostr.Event { return sealed(t, evt, serverKey, wrapKind) }
				for _, evt := range tt.deliver(wrap, messages[0], messages[1]) {
					pool.feed <- evt
				}
				if got := client.receive(t); len(got) != tt.wantMessages {
					t.Errorf("the server sent %d replies, want %d", len(got), tt.wantMessages)
				}
				if got := key.decrypted.Load(); got != tt.wantDecrypted {
					t.Errorf("the server decrypted %d times, want %d", got, tt.wantDecrypted)
				}
			})
		})
		t.Run("client: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := newPeer(t, memrelay.New())
				pool := feedPool{Pool: server.pool, feed: make(chan nostr.Event)}
				opts := testOptions(t, pool, server.pubKey)
				key := &countingKeyer{Keyer: opts.Signer}
				opts.Signer, opts.Encryption = key, tt.mode
				conn := connect(t, newTransport(t, opts))
				clientKey, err := key.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				one := server.event(t, nostr.Event{PubKey: clientKey}, core.KindMessage, notification)
				two := server.event(t, nostr.Event{PubKey: clientKey}, core.KindMessage, serverRequest)
				wrap := func(evt nostr.Event, wrapKind int) nostr.Event { return sealed(t, evt, clientKey, wrapKind) }
				for _, evt := range tt.deliver(wrap, one, two) {
					pool.feed <- evt
				}
				if got := readAll(t, conn); len(got) != tt.wantMessages {
					t.Errorf("the client read %q, want %d messages", got, tt.wantMessages)
				}
				if got := key.decrypted.Load(); got != tt.wantDecrypted {
					t.Errorf("the client decrypted %d times, want %d", got, tt.wantDecrypted)
				}
			})
		})
	}
}

// numberedID returns an event id that no real event has.
func numberedID(n int) nostr.ID {
	var id nostr.ID
	binary.BigEndian.PutUint64(id[:], uint64(n))
	return id
}

// When many messages have arrived since, a server or client that has forgotten a gift
// wrap still knows the message in it.
//
// src/transport/nostr-transport-deduplication.test.ts: "server: retains earliest inner event across >20,000
// events within 30-minute window even after outer LRU eviction"
func TestConformanceDeduplication_ManyMessages(t *testing.T) {
	// The TypeScript test also fills the caches directly.
	fill := func(o *opener, seen *messageLog) {
		for n := range core.DedupSize {
			o.seen.Add(numberedID(n))
		}
		for n := range 2 * core.DedupSize {
			seen.add(numberedID(n), nostr.Now())
		}
	}
	steps := []struct {
		name          string
		evt           int // 0 is the earliest message, 1 the latest
		wantMessages  int
		wantDecrypted int32
	}{
		{name: "earliest", evt: 0, wantMessages: 1, wantDecrypted: 1},
		{name: "latest", evt: 1, wantMessages: 1, wantDecrypted: 2},
		{name: "earliest again", evt: 0, wantMessages: 0, wantDecrypted: 3},
	}

	t.Run("server", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pool := feedPool{Pool: memrelay.New(), feed: make(chan nostr.Event)}
			opts := serverOptions(t, pool)
			key := &countingKeyer{Keyer: opts.Signer}
			opts.Signer, opts.Encryption = key, core.EncryptionRequired
			server, serverKey := startServer(t, opts)
			client := newPeer(t, pool.Pool)
			var wraps [2]nostr.Event
			for i := range wraps {
				message := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(i, "echo", `{"message":"hi"}`))
				wraps[i] = sealed(t, message, serverKey, persistent)
			}
			for i, step := range steps {
				if i == 1 {
					fill(server.opener, server.seen)
				}
				pool.feed <- wraps[step.evt]
				if got := client.receive(t); len(got) != step.wantMessages {
					t.Errorf("%s: the server sent %d replies, want %d", step.name, len(got), step.wantMessages)
				}
				if got := key.decrypted.Load(); got != step.wantDecrypted {
					t.Errorf("%s: the server has decrypted %d times, want %d", step.name, got, step.wantDecrypted)
				}
			}
		})
	})
	t.Run("client", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			server := newPeer(t, memrelay.New())
			pool := feedPool{Pool: server.pool, feed: make(chan nostr.Event)}
			opts := testOptions(t, pool, server.pubKey)
			key := &countingKeyer{Keyer: opts.Signer}
			opts.Signer, opts.Encryption = key, core.EncryptionRequired
			conn := connect(t, newTransport(t, opts))
			clientKey, err := key.GetPublicKey(t.Context())
			if err != nil {
				t.Fatalf("GetPublicKey: %v", err)
			}
			var wraps [2]nostr.Event
			for i, content := range []string{notification, serverRequest} {
				message := server.event(t, nostr.Event{PubKey: clientKey}, core.KindMessage, content)
				wraps[i] = sealed(t, message, clientKey, persistent)
			}
			for i, step := range steps {
				if i == 1 {
					fill(conn.(*clientConn).opener, conn.(*clientConn).seen)
				}
				pool.feed <- wraps[step.evt]
				if got := readAll(t, conn); len(got) != step.wantMessages {
					t.Errorf("%s: the client read %q, want %d messages", step.name, got, step.wantMessages)
				}
				if got := key.decrypted.Load(); got != step.wantDecrypted {
					t.Errorf("%s: the client has decrypted %d times, want %d", step.name, got, step.wantDecrypted)
				}
			}
		})
	})
}

// sealedAt is sealed for a gift wrap that says it is from another time.
func sealedAt(t *testing.T, evt nostr.Event, recipient nostr.PubKey, createdAt time.Time) nostr.Event {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	ciphertext, err := key.Encrypt(t.Context(), evt.String(), recipient)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	wrap, err := signer.Sign(t.Context(), key, core.EventTemplate{
		Kind:      persistent,
		CreatedAt: createdAt.Unix(),
		Tags:      [][]string{{"p", recipient.Hex()}},
		Content:   ciphertext,
	})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return wrap
}

// The time on a gift wrap says nothing about the message in it.
//
// src/transport/nostr-transport-deduplication.test.ts: "server: NIP-59 randomized outer timestamps do not
// control inner event retention"
func TestConformanceDeduplication_WrapTimestamps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := feedPool{Pool: memrelay.New(), feed: make(chan nostr.Event)}
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionRequired
		server, serverKey := startServer(t, opts)
		client := newPeer(t, pool.Pool)
		const day = 24 * time.Hour
		start := time.Now()
		first := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "echo", `{"message":"first"}`))
		time.Sleep(100 * time.Second)
		second := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(2, "echo", `{"message":"second"}`))

		steps := []struct {
			name    string
			message nostr.Event
			wrapped time.Time
			want    int
		}{
			{name: "wrap from the past", message: first, wrapped: start.Add(-2 * day), want: 1},
			{name: "wrap from the future", message: second, wrapped: start.Add(10 * day), want: 1},
			{name: "first message again", message: first, wrapped: start.Add(-day), want: 0},
		}
		for _, step := range steps {
			pool.feed <- sealedAt(t, step.message, serverKey, step.wrapped)
			if got := client.receive(t); len(got) != step.want {
				t.Errorf("%s: the server sent %d replies, want %d", step.name, len(got), step.want)
			}
		}
		if server.seen.newest != second.CreatedAt {
			t.Errorf("the newest message is from %d, want the time of the second message, %d", server.seen.newest, second.CreatedAt)
		}
	})
}
