package transport

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/giftwrap"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const (
	persistent = core.KindGiftWrap
	ephemeral  = core.KindEphemeralGiftWrap
)

func formName(wrapKind int) string {
	return map[int]string{plaintext: "plaintext", persistent: "kind 1059", ephemeral: "kind 21059"}[wrapKind]
}

func publish(t *testing.T, pool relay.Pool, evt nostr.Event) {
	t.Helper()
	if err := pool.Publish(t.Context(), testURLs, evt); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func sealed(t *testing.T, evt nostr.Event, recipient nostr.PubKey, wrapKind int) nostr.Event {
	t.Helper()
	evt, err := seal(evt, recipient, wrapKind)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	return evt
}

// sendSealed is send with a gift wrap, unless wrapKind is plaintext. It returns the
// message, not the wrap.
func (p *peer) sendSealed(t *testing.T, to nostr.PubKey, wrapKind int, content string, tags ...[]string) nostr.Event {
	t.Helper()
	evt := p.event(t, nostr.Event{PubKey: to}, core.KindMessage, content, tags...)
	publish(t, p.pool, sealed(t, evt, to, wrapKind))
	return evt
}

// open returns the message in evt, and the kind of its gift wrap or plaintext.
func (p *peer) open(t *testing.T, evt nostr.Event) (nostr.Event, int) {
	t.Helper()
	if evt.Kind == core.KindMessage {
		return evt, plaintext
	}
	if want := (nostr.Tags{{"p", p.pubKey.Hex()}}); !reflect.DeepEqual(evt.Tags, want) {
		t.Errorf("the gift wrap has the tags %v, want %v", evt.Tags, want)
	}
	inner, err := giftwrap.Unwrap(t.Context(), evt, p.signer)
	if err != nil {
		t.Fatalf("Unwrap: %v", err)
	}
	return inner, int(evt.Kind)
}

// expectSealed fails unless the peer receives content in this form, and nothing else,
// with an e tag for request. A nil request means no e tag. It returns the message.
func (p *peer) expectSealed(t *testing.T, step, content string, wrapKind int, request *nostr.Event) nostr.Event {
	t.Helper()
	evt, gotKind := p.open(t, p.receiveOne(t))
	want := nostr.Tags{{"p", p.pubKey.Hex()}}
	if request != nil {
		want = append(want, eTag(*request))
	}
	if evt.Content != content || !reflect.DeepEqual(evt.Tags, want) {
		t.Errorf("%s: received %v, want %s with the tags %v", step, evt, content, want)
	}
	if gotKind != wrapKind {
		t.Errorf("%s: received it as %s, want %s", step, formName(gotKind), formName(wrapKind))
	}
	return evt
}

// Every client mode with every server mode: who can talk, and in which form.
func TestEncryptionModeMatrix(t *testing.T) {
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
				all, err := pool.Subscribe(t.Context(), testURLs, nostr.Filter{})
				if err != nil {
					t.Fatalf("Subscribe: %v", err)
				}
				observer := &peer{events: all}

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

				var toServer, toClient int
				for _, evt := range observer.receive(t) {
					if encrypted := evt.Kind != core.KindMessage; encrypted != tt.encrypted {
						t.Errorf("an event has kind %d, want encrypted: %v", evt.Kind, tt.encrypted)
					}
					if evt.Tags.Find("p")[1] == serverKey.Hex() {
						toServer++
					} else {
						toClient++
					}
				}
				if toServer == 0 || (toClient > 0) != tt.talk {
					t.Errorf("%d events went to the server and %d to the client, want them to talk: %v", toServer, toClient, tt.talk)
				}
				if open := server.openSessions(); open > 0 && !tt.talk {
					t.Error("the server opened a session for a client that it ignores")
				}
			})
		})
	}
}

// Which forms of a message each mode reads. It is the same for a client and a server.
func TestEncryptionModeAccepts(t *testing.T) {
	tests := []struct {
		mode  core.EncryptionMode
		reads []int
	}{
		{core.EncryptionOptional, []int{plaintext, persistent, ephemeral}},
		{core.EncryptionRequired, []int{persistent, ephemeral}},
		{core.EncryptionDisabled, []int{plaintext}},
	}
	for _, tt := range tests {
		for _, wrapMode := range []core.GiftWrapMode{core.GiftWrapOptional, core.GiftWrapEphemeral, core.GiftWrapPersistent} {
			for _, wrapKind := range []int{plaintext, persistent, ephemeral} {
				reads := slices.Contains(tt.reads, wrapKind)
				name := fmt.Sprintf("%v, gift wraps %v, %s", tt.mode, wrapMode, formName(wrapKind))
				t.Run("server "+name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						pool := memrelay.New()
						opts := serverOptions(t, pool)
						opts.Encryption, opts.GiftWrap = tt.mode, wrapMode
						_, serverKey := startServer(t, opts)
						client := newPeer(t, pool)
						client.sendSealed(t, serverKey, wrapKind, toolCall(1, "echo", `{"message":"hi"}`))
						if got := client.receive(t); (len(got) == 1) != reads {
							t.Errorf("the server sent %d replies, want it to read the request: %v", len(got), reads)
						}
					})
				})
				t.Run("client "+name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						pool := memrelay.New()
						server := newPeer(t, pool)
						opts := testOptions(t, pool, server.pubKey)
						opts.Encryption, opts.GiftWrap = tt.mode, wrapMode
						conn := connect(t, newTransport(t, opts))
						clientKey, err := opts.Signer.GetPublicKey(t.Context())
						if err != nil {
							t.Fatalf("GetPublicKey: %v", err)
						}
						server.sendSealed(t, clientKey, wrapKind, notification)
						var want []string
						if reads {
							want = []string{notification}
						}
						if got := readAll(t, conn); !slices.Equal(got, want) {
							t.Errorf("received %q, want %q", got, want)
						}
					})
				})
			}
		}
	}
}

// The form of everything that a server sends in a session.
func TestServerWrapKind(t *testing.T) {
	tests := []struct {
		name      string
		mode      core.GiftWrapMode
		advertise bool // the client says that it supports ephemeral gift wraps
		arrives   int  // the form of the client's messages
		want      int
	}{
		{name: "mirrors 1059", mode: core.GiftWrapOptional, arrives: persistent, want: persistent},
		{name: "mirrors 21059", mode: core.GiftWrapOptional, arrives: ephemeral, want: ephemeral},
		{name: "the client supports 21059", mode: core.GiftWrapOptional, advertise: true, arrives: persistent, want: ephemeral},
		{name: "always 21059", mode: core.GiftWrapEphemeral, arrives: persistent, want: ephemeral},
		{name: "always 1059", mode: core.GiftWrapPersistent, advertise: true, arrives: ephemeral, want: persistent},
		{name: "plaintext", mode: core.GiftWrapOptional, advertise: true, arrives: plaintext, want: plaintext},
		{name: "plaintext to an ephemeral server", mode: core.GiftWrapEphemeral, arrives: plaintext, want: plaintext},
		{name: "plaintext to a persistent server", mode: core.GiftWrapPersistent, arrives: plaintext, want: plaintext},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Encryption, opts.GiftWrap = core.EncryptionOptional, tt.mode
				_, serverKey, conns := openConnWith(t, opts)
				client := newPeer(t, pool)
				var tags [][]string
				if tt.advertise {
					tags = [][]string{{"support_encryption"}, {"support_encryption_ephemeral"}}
				}
				request := client.sendSealed(t, serverKey, tt.arrives, openRequest("1", `"token"`), tags...)
				conn := <-conns
				readAll(t, conn)

				write(t, conn, notification)
				first, wrapKind := client.open(t, client.receiveOne(t)) // has the common tags too
				if first.Content != notification || wrapKind != tt.want {
					t.Errorf("the first message is %s as %s, want it as %s", first.Content, formName(wrapKind), formName(tt.want))
				}
				write(t, conn, progressOf(`"token"`))
				client.expectSealed(t, "progress", progressOf(`"token"`), tt.want, &request)
				write(t, conn, answerTo("1"))
				client.expectSealed(t, "response", answerTo("1"), tt.want, &request)

				// The client answers the server's request by the id of the message, not of its wrap.
				write(t, conn, serverRequest)
				question := client.expectSealed(t, "request", serverRequest, tt.want, nil)
				client.sendSealed(t, serverKey, tt.arrives, answerTo("7"), eTag(question))
				if got := readAll(t, conn); !slices.Equal(got, []string{answerTo("7")}) {
					t.Errorf("the server read %q, want the answer to its request", got)
				}
			})
		})
	}
}

// Each reply has the form of its own request, even if the client mixes them.
func TestServerMirrorsEachRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionOptional
		_, serverKey, conns := openConnWith(t, opts)
		client := newPeer(t, pool)

		forms := []int{persistent, plaintext, ephemeral}
		requests := make([]nostr.Event, len(forms))
		for i, wrapKind := range forms {
			requests[i] = client.sendSealed(t, serverKey, wrapKind, openRequest(fmt.Sprint(i), fmt.Sprintf(`"token %d"`, i)))
		}
		conn := <-conns
		readAll(t, conn)

		write(t, conn, notification)
		if _, wrapKind := client.open(t, client.receiveOne(t)); wrapKind != ephemeral {
			t.Errorf("a notification arrives as %s, want the form of the latest message", formName(wrapKind))
		}
		for i, wrapKind := range forms {
			token := fmt.Sprintf(`"token %d"`, i)
			write(t, conn, progressOf(token))
			client.expectSealed(t, "progress", progressOf(token), wrapKind, &requests[i])
			write(t, conn, answerTo(fmt.Sprint(i)))
			client.expectSealed(t, "response", answerTo(fmt.Sprint(i)), wrapKind, &requests[i])
		}
	})
}

// A client can say later than in its first message that it supports ephemeral gift
// wraps, and has to say it only once.
func TestServerLearnsLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionOptional
		_, serverKey := startServer(t, opts)
		client := newPeer(t, pool)
		steps := []struct {
			tags [][]string
			want int
		}{
			{want: persistent},
			{tags: [][]string{{"support_encryption"}}, want: persistent},
			{tags: [][]string{{"support_encryption_ephemeral"}}, want: ephemeral},
			{want: ephemeral},
		}
		for i, step := range steps {
			client.sendSealed(t, serverKey, persistent, toolCall(i, "echo", `{"message":"hi"}`), step.tags...)
			if _, wrapKind := client.open(t, client.receiveOne(t)); wrapKind != step.want {
				t.Errorf("reply %d arrives as %s, want %s", i, formName(wrapKind), formName(step.want))
			}
		}
	})
}

// A session knows the form of the client's first message before it reads that message,
// so whatever it writes first is not in plaintext by mistake.
func TestServerWritesBeforeItReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionRequired
		server, _, conns := openConnWith(t, opts)
		client := newPeer(t, pool)
		flags := [][]string{{"support_encryption"}, {"support_encryption_ephemeral"}}
		first := client.event(t, nostr.Event{}, core.KindMessage, openRequest("1", "1"), flags...)

		server.openSession(t.Context(), received{event: first, wrapKind: persistent}, false)
		write(t, <-conns, notification)
		if _, wrapKind := client.open(t, client.receiveOne(t)); wrapKind != ephemeral {
			t.Errorf("the notification arrives as %s, want %s", formName(wrapKind), formName(ephemeral))
		}
	})
}

// An error without a session also has the form of the request.
func TestServerRefusalWrapKind(t *testing.T) {
	tests := []struct {
		mode          core.GiftWrapMode
		arrives, want int
	}{
		{core.GiftWrapOptional, plaintext, plaintext},
		{core.GiftWrapOptional, persistent, persistent},
		{core.GiftWrapOptional, ephemeral, ephemeral},
		{core.GiftWrapEphemeral, persistent, ephemeral},
		{core.GiftWrapPersistent, ephemeral, persistent},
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

// The gift wrap kind of a client's first three requests.
func TestClientWrapKind(t *testing.T) {
	supports := [][]string{{"support_encryption"}, {"support_encryption_ephemeral"}}
	tests := []struct {
		name      string
		mode      core.GiftWrapMode
		announced bool       // we know from its announcement that the server supports 21059
		tags      [][]string // of the server's first message
		stranger  bool       // someone else sends that message
		want      []int
	}{
		{name: "the server supports nothing", want: []int{persistent, persistent, persistent}},
		{name: "the server supports only 1059", tags: supports[:1], want: []int{persistent, persistent, persistent}},
		{name: "learns from the first message", tags: supports, want: []int{persistent, ephemeral, ephemeral}},
		{name: "learns from the announcement", announced: true, want: []int{ephemeral, ephemeral, ephemeral}},
		{name: "learns nothing from others", tags: supports, stranger: true, want: []int{persistent, persistent, persistent}},
		{name: "always 21059", mode: core.GiftWrapEphemeral, want: []int{ephemeral, ephemeral, ephemeral}},
		{name: "always 1059", mode: core.GiftWrapPersistent, announced: true, tags: supports, want: []int{persistent, persistent, persistent}},
	}
	for _, tt := range tests {
		for _, encryption := range []core.EncryptionMode{core.EncryptionOptional, core.EncryptionRequired, core.EncryptionDisabled} {
			t.Run(fmt.Sprintf("%s, encryption %v", tt.name, encryption), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					pool := memrelay.New()
					server, stranger := newPeer(t, pool), newPeer(t, pool)
					opts := testOptions(t, pool, server.pubKey)
					opts.Encryption, opts.GiftWrap = encryption, tt.mode
					opts.ServerCapabilities.EphemeralEncryption = tt.announced
					conn := connect(t, newTransport(t, opts))

					want := tt.want
					replyKind := persistent
					if encryption == core.EncryptionDisabled {
						want = []int{plaintext, plaintext, plaintext}
						replyKind = plaintext
					}
					var got []int
					for i := range want {
						write(t, conn, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i))
						request, wrapKind := server.open(t, <-server.events)
						got = append(got, wrapKind)
						if i == 0 && tt.stranger {
							stranger.sendSealed(t, request.PubKey, replyKind, answerTo("0"), append(tt.tags, eTag(request))...)
							readAll(t, conn)
							continue
						}
						tags := [][]string{eTag(request)}
						if i == 0 {
							tags = append(tags, tt.tags...)
						}
						server.sendSealed(t, request.PubKey, replyKind, answerTo(fmt.Sprint(i)), tags...)
						if got := readAll(t, conn); !slices.Equal(got, []string{answerTo(fmt.Sprint(i))}) {
							t.Fatalf("request %d: read %q, want its answer", i, got)
						}
					}
					if !slices.Equal(got, want) {
						t.Errorf("the requests have the kinds %v, want %v", got, want)
					}
				})
			})
		}
	}
}

// The capability tags of a client's first request, and of a server's first message.
func TestFirstMessageTags(t *testing.T) {
	flag := nostr.Tag{"support_encryption"}
	ephemeralFlag := nostr.Tag{"support_encryption_ephemeral"}
	tests := []struct {
		mode     core.EncryptionMode
		wrapMode core.GiftWrapMode
		want     nostr.Tags
	}{
		{core.EncryptionOptional, core.GiftWrapOptional, nostr.Tags{flag, ephemeralFlag}},
		{core.EncryptionOptional, core.GiftWrapEphemeral, nostr.Tags{flag, ephemeralFlag}},
		{core.EncryptionOptional, core.GiftWrapPersistent, nostr.Tags{flag}},
		{core.EncryptionRequired, core.GiftWrapOptional, nostr.Tags{flag, ephemeralFlag}},
		{core.EncryptionRequired, core.GiftWrapEphemeral, nostr.Tags{flag, ephemeralFlag}},
		{core.EncryptionRequired, core.GiftWrapPersistent, nostr.Tags{flag}},
		{core.EncryptionDisabled, core.GiftWrapOptional, nil},
		{core.EncryptionDisabled, core.GiftWrapEphemeral, nil},
		{core.EncryptionDisabled, core.GiftWrapPersistent, nil},
	}
	for _, tt := range tests {
		name := fmt.Sprintf("%v, gift wraps %v", tt.mode, tt.wrapMode)
		t.Run("client "+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				opts.Encryption, opts.GiftWrap = tt.mode, tt.wrapMode
				conn := connect(t, newTransport(t, opts))
				toServer := nostr.Tag{"p", server.pubKey.Hex()}
				for i, want := range []nostr.Tags{append(nostr.Tags{toServer}, tt.want...), {toServer}} {
					write(t, conn, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i))
					if evt, _ := server.open(t, <-server.events); !reflect.DeepEqual(evt.Tags, want) {
						t.Errorf("request %d: tags = %v, want %v", i, evt.Tags, want)
					}
				}
			})
		})
		t.Run("server "+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Encryption, opts.GiftWrap = tt.mode, tt.wrapMode
				opts.Info = ServerInfo{Name: "My server"}
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool)
				sendAs := persistent
				if tt.mode == core.EncryptionDisabled {
					sendAs = plaintext
				}
				common := append(nostr.Tags{{"name", "My server"}}, tt.want...)
				for i, extra := range []nostr.Tags{common, nil} {
					request := client.sendSealed(t, serverKey, sendAs, toolCall(i, "echo", `{"message":"hi"}`))
					want := append(nostr.Tags{{"p", client.pubKey.Hex()}, eTag(request)}, extra...)
					if evt, _ := client.open(t, client.receiveOne(t)); !reflect.DeepEqual(evt.Tags, want) {
						t.Errorf("message %d: tags = %v, want %v", i, evt.Tags, want)
					}
				}
			})
		})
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
func TestEncryptedDuplicates(t *testing.T) {
	tests := []struct {
		name string
		// deliver returns the events to deliver, given two messages.
		deliver       func(wrap func(evt nostr.Event, wrapKind int) nostr.Event, one, two nostr.Event) []nostr.Event
		wantDecrypted int32
		wantMessages  int
	}{
		{
			name: "one wrap twice",
			deliver: func(wrap func(nostr.Event, int) nostr.Event, one, _ nostr.Event) []nostr.Event {
				wrapped := wrap(one, persistent)
				return []nostr.Event{wrapped, wrapped}
			},
			wantDecrypted: 1, wantMessages: 1,
		},
		{
			name: "one message in two wraps",
			deliver: func(wrap func(nostr.Event, int) nostr.Event, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{wrap(one, persistent), wrap(one, ephemeral)}
			},
			wantDecrypted: 2, wantMessages: 1,
		},
		{
			name: "one message in plaintext and in a wrap",
			deliver: func(wrap func(nostr.Event, int) nostr.Event, one, _ nostr.Event) []nostr.Event {
				return []nostr.Event{one, wrap(one, ephemeral)}
			},
			wantDecrypted: 1, wantMessages: 1,
		},
		{
			name: "two messages",
			deliver: func(wrap func(nostr.Event, int) nostr.Event, one, two nostr.Event) []nostr.Event {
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
				opts.Signer, opts.Encryption = key, core.EncryptionOptional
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
				opts.Signer, opts.Encryption = key, core.EncryptionOptional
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

// A copy of a wrap with a wrong signature does not make the server drop the real one.
func TestServerFakeCopyOfWrap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := feedPool{Pool: memrelay.New(), feed: make(chan nostr.Event)}
		opts := serverOptions(t, pool)
		opts.Encryption = core.EncryptionRequired
		_, serverKey := startServer(t, opts)
		client := newPeer(t, pool.Pool)
		request := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "echo", `{"message":"hi"}`))
		wrap := sealed(t, request, serverKey, ephemeral)
		fake := wrap
		fake.Sig[0] ^= 1
		pool.feed <- fake
		pool.feed <- wrap
		if got := client.receive(t); len(got) != 1 {
			t.Errorf("the server sent %d replies, want 1", len(got))
		}
	})
}

// Wraps that anyone can send. Each is dropped, and the next good message still arrives.
func TestHostileWraps(t *testing.T) {
	stranger := nostr.Generate()
	tests := []struct {
		name string
		// wrap returns a wrap for victim, given a message that sender signed for the victim.
		wrap  func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event
		reads bool // the message is good after all
	}{
		{
			name: "good",
			wrap: func(t *testing.T, _ *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				return sealed(t, message, victim, ephemeral)
			},
			reads: true,
		},
		{
			name: "no p tag in the message",
			wrap: func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				template := core.EventTemplate{Kind: core.KindMessage, Content: message.Content, CreatedAt: time.Now().Unix()}
				evt, err := signer.Sign(t.Context(), sender.signer, template)
				if err != nil {
					t.Fatalf("Sign: %v", err)
				}
				return sealed(t, evt, victim, ephemeral)
			},
			reads: true,
		},
		{
			name: "message for someone else",
			wrap: func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				evt := sender.event(t, nostr.Event{PubKey: stranger.Public()}, core.KindMessage, message.Content)
				return sealed(t, evt, victim, ephemeral)
			},
		},
		{
			name: "changed message",
			wrap: func(t *testing.T, _ *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				message.Content += " "
				return sealed(t, message, victim, ephemeral)
			},
		},
		{
			name: "forged sender",
			wrap: func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				if err := message.Sign(stranger); err != nil {
					t.Fatalf("Sign: %v", err)
				}
				message.PubKey = sender.pubKey
				message.ID = message.GetID()
				return sealed(t, message, victim, ephemeral)
			},
		},
		{
			name: "another kind of event",
			wrap: func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				return sealed(t, sender.event(t, nostr.Event{PubKey: victim}, 1, message.Content), victim, ephemeral)
			},
		},
		{
			name: "wrap in a wrap",
			wrap: func(t *testing.T, _ *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				return sealed(t, sealed(t, message, victim, ephemeral), victim, ephemeral)
			},
		},
		{
			name: "encrypted for someone else",
			wrap: func(t *testing.T, _ *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				wrap := sealed(t, message, stranger.Public(), ephemeral)
				wrap.Tags = nostr.Tags{{"p", victim.Hex()}}
				if err := wrap.Sign(nostr.Generate()); err != nil {
					t.Fatalf("Sign: %v", err)
				}
				return wrap
			},
		},
		{
			name: "not encrypted",
			wrap: func(t *testing.T, sender *peer, victim nostr.PubKey, message nostr.Event) nostr.Event {
				return sender.event(t, nostr.Event{PubKey: victim}, ephemeral, message.String())
			},
		},
	}
	for _, tt := range tests {
		t.Run("server: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.Encryption = core.EncryptionOptional
				_, serverKey := startServer(t, opts)
				client := newPeer(t, pool)
				message := client.event(t, nostr.Event{PubKey: serverKey}, core.KindMessage, toolCall(1, "echo", `{"message":"hostile"}`))
				publish(t, pool, tt.wrap(t, client, serverKey, message))
				if got := client.receive(t); (len(got) == 1) != tt.reads {
					t.Errorf("the server sent %d replies, want it to read the message: %v", len(got), tt.reads)
				}
				client.sendSealed(t, serverKey, ephemeral, toolCall(2, "echo", `{"message":"good"}`))
				if evt, _ := client.open(t, client.receiveOne(t)); evt.Content != toolResult(2, "good") {
					t.Errorf("received %s after it, want the answer to a good request", evt.Content)
				}
			})
		})
		t.Run("client: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				opts.Encryption = core.EncryptionOptional
				conn := connect(t, newTransport(t, opts))
				clientKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				message := server.event(t, nostr.Event{PubKey: clientKey}, core.KindMessage, notification)
				publish(t, pool, tt.wrap(t, server, clientKey, message))
				server.sendSealed(t, clientKey, ephemeral, serverRequest)
				want := []string{serverRequest}
				if tt.reads {
					want = []string{notification, serverRequest}
				}
				if got := readAll(t, conn); !slices.Equal(got, want) {
					t.Errorf("received %q, want %q", got, want)
				}
			})
		})
	}
}

// A client accepts wrapped messages only from its server, and matches a response by
// the id of its request, not by the id of the request's wrap.
func TestClientEncryptedResponse(t *testing.T) {
	tests := []struct {
		name     string
		stranger bool
		eTag     func(request, wrap nostr.Event) []string
		want     []string
	}{
		{name: "from the server", eTag: func(request, _ nostr.Event) []string { return eTag(request) }, want: []string{response}},
		{name: "from someone else", stranger: true, eTag: func(request, _ nostr.Event) []string { return eTag(request) }},
		{name: "names the wrap", eTag: func(_, wrap nostr.Event) []string { return eTag(wrap) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, stranger := newPeer(t, pool), newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				opts.Encryption = core.EncryptionRequired
				conn := connect(t, newTransport(t, opts))
				write(t, conn, request)
				wrap := <-server.events
				evt, _ := server.open(t, wrap)
				from := server
				if tt.stranger {
					from = stranger
				}
				from.sendSealed(t, evt.PubKey, persistent, response, tt.eTag(evt, wrap))
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// silentKeyer is a bunker that does not answer when asked to decrypt.
type silentKeyer struct {
	nostr.Keyer
	silent atomic.Bool
}

func (k *silentKeyer) Decrypt(ctx context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	if k.silent.Load() {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return k.Keyer.Decrypt(ctx, ciphertext, sender)
}

// A signer that does not answer costs a server one message, and does not keep Run
// from ending.
func TestServerSilentSigner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		key := &silentKeyer{Keyer: opts.Signer}
		opts.Signer, opts.Encryption = key, core.EncryptionOptional
		server, err := NewServer(opts)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		serverKey, err := key.GetPublicKey(t.Context())
		if err != nil {
			t.Fatalf("GetPublicKey: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- server.Run(ctx) }()
		synctest.Wait()

		client := newPeer(t, pool)
		key.silent.Store(true)
		client.sendSealed(t, serverKey, ephemeral, toolCall(1, "echo", `{"message":"lost"}`))
		synctest.Wait()
		key.silent.Store(false)
		client.sendSealed(t, serverKey, ephemeral, toolCall(2, "echo", `{"message":"hi"}`))
		time.Sleep(core.Timeout)
		if evt, _ := client.open(t, client.receiveOne(t)); evt.Content != toolResult(2, "hi") {
			t.Errorf("received %s, want the answer to the second request", evt.Content)
		}

		key.silent.Store(true)
		client.sendSealed(t, serverKey, ephemeral, toolCall(3, "echo", `{"message":"lost"}`))
		synctest.Wait()
		start := time.Now()
		cancel()
		if err := <-done; err != nil || time.Since(start) != 0 {
			t.Errorf("Run returned %v after %v, want nil at once", err, time.Since(start))
		}
	})
}

// A client whose signer does not answer still gets its timeout, and can close.
func TestClientSilentSigner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		opts := testOptions(t, pool, server.pubKey)
		key := &silentKeyer{Keyer: opts.Signer}
		key.silent.Store(true)
		opts.Signer, opts.Encryption = key, core.EncryptionRequired
		conn := connect(t, newTransport(t, opts))

		write(t, conn, request)
		evt, _ := server.open(t, <-server.events)
		server.sendSealed(t, evt.PubKey, ephemeral, response, eTag(evt))
		msg, err := conn.Read(t.Context())
		if answer, ok := msg.(*jsonrpc.Response); err != nil || !ok || answer.Error == nil {
			t.Errorf("Read = %v, %v, want an error response", msg, err)
		}

		server.sendSealed(t, evt.PubKey, ephemeral, notification)
		synctest.Wait()
		start := time.Now()
		if err := conn.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if _, err := conn.Read(t.Context()); err == nil || time.Since(start) != 0 {
			t.Errorf("Read returned %v after %v, want an error at once", err, time.Since(start))
		}
	})
}
