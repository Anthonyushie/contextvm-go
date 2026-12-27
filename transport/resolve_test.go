package transport

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/discovery"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const (
	discoveryA = "ws://discovery-a"
	discoveryB = "ws://discovery-b"
)

// noPool fails the test when something uses it.
type noPool struct {
	relay.Pool
	t *testing.T
}

func (p noPool) Subscribe(context.Context, []string, nostr.Filter) (<-chan nostr.Event, error) {
	p.t.Error("looked for a relay list")
	return nil, errors.New("not allowed")
}

// relayList returns a kind 10002 event by key from the given time, with one r tag for
// each url. A url can have a mark after a space.
func relayList(t *testing.T, key nostr.Keyer, createdAt time.Time, urls ...string) nostr.Event {
	t.Helper()
	template := core.EventTemplate{Kind: core.KindRelayList, CreatedAt: createdAt.Unix()}
	for _, url := range urls {
		template.Tags = append(template.Tags, append([]string{"r"}, strings.Split(url, " ")...))
	}
	evt, err := signer.Sign(t.Context(), key, template)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return evt
}

// Where the relays come from. The server's list is on both discovery relays, unless the
// test says otherwise.
func TestResolveRelaysOrder(t *testing.T) {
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
		noLookup   bool // must not look for the server's list
		wantErr    string
	}{
		{name: "configured relays win", configured: configured, hints: hints, listed: listed, discovery: discoveryRelays, fallback: fallback, want: configured, noLookup: true},
		{name: "then the hints", hints: hints, listed: listed, discovery: discoveryRelays, fallback: fallback, want: hints, noLookup: true},
		{name: "then the server's list", listed: listed, discovery: discoveryRelays, fallback: fallback, want: listed},
		{name: "then the fallback relays", discovery: discoveryRelays, fallback: fallback, want: fallback},
		{name: "then the discovery relays", discovery: discoveryRelays, want: discoveryRelays},
		{name: "nothing", wantErr: "no relays are given"},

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
				var pool relay.Pool = relays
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

// Of all lists, only the newest one by the server counts.
func TestResolveRelaysChoosesList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := memrelay.New()
		server, stranger := newPeer(t, relays), newPeer(t, relays)
		now := time.Now()
		for url, evt := range map[string]nostr.Event{
			discoveryA: relayList(t, server.signer, now.Add(-time.Hour), "ws://old"),
			discoveryB: relayList(t, server.signer, now, "ws://new"),
		} {
			if err := relays.Publish(t.Context(), []string{url}, evt); err != nil {
				t.Fatalf("Publish: %v", err)
			}
		}
		foreign := relayList(t, stranger.signer, now.Add(time.Hour), "ws://stranger")
		note := foreign
		note.Kind, note.PubKey = 1, server.pubKey // relays can also send something else
		tests := []struct {
			name  string
			pool  relay.Pool
			order []string
		}{
			{name: "newest last", pool: relays, order: []string{discoveryA, discoveryB}},
			{name: "newest first", pool: relays, order: []string{discoveryB, discoveryA}},
			{name: "relay sends other events", pool: &lyingPool{Pool: relays, extra: []nostr.Event{foreign, note}}, order: []string{discoveryA, discoveryB}},
		}
		for _, tt := range tests {
			got, _, err := ResolveRelays(t.Context(), tt.pool, server.pubKey.Hex(), nil, tt.order, []string{"ws://fallback"})
			if err != nil || !slices.Equal(got, []string{"ws://new"}) {
				t.Errorf("%s: ResolveRelays returned %v and %v, want ws://new", tt.name, got, err)
			}
		}
	})
}

// lyingPool also delivers events that nobody asked for.
type lyingPool struct {
	relay.Pool
	extra []nostr.Event
}

func (p *lyingPool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	events, err := p.Pool.Subscribe(ctx, urls, f)
	if err != nil {
		return nil, err
	}
	out := make(chan nostr.Event)
	go func() {
		defer close(out)
		for _, evt := range p.extra {
			select {
			case out <- evt:
			case <-ctx.Done():
				return
			}
		}
		for evt := range events {
			select {
			case out <- evt:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// The list that package discovery publishes is the one that ResolveRelays finds.
func TestResolveRelaysAfterPublishRelayList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		if err := discovery.PublishRelayList(t.Context(), server.signer, pool, testURLs, []string{discoveryA}); err != nil {
			t.Fatalf("PublishRelayList: %v", err)
		}
		got, _, err := ResolveRelays(t.Context(), pool, server.pubKey.Hex(), nil, []string{discoveryA}, nil)
		if err != nil || !slices.Equal(got, testURLs) {
			t.Errorf("ResolveRelays returned %v and %v, want %v", got, err, testURLs)
		}
	})
}

func TestResolveRelaysServer(t *testing.T) {
	keys := signer.Generate()
	pubKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
	if err != nil {
		t.Fatalf("PubKeyFromHex: %v", err)
	}
	tests := []struct {
		name   string
		server string
		valid  bool
	}{
		{name: "npub", server: keys.Npub, valid: true},
		{name: "nprofile", server: nip19.EncodeNprofile(pubKey, nil), valid: true},
		{name: "nprofile with relays", server: nip19.EncodeNprofile(pubKey, []string{"ws://hint"}), valid: true},
		{name: "hex", server: keys.PubKeyHex, valid: true},
		{name: "upper case hex", server: strings.ToUpper(keys.PubKeyHex), valid: true},
		{name: "empty", server: ""},
		{name: "secret key", server: keys.Nsec},
		{name: "note", server: nip19.EncodeNevent(nostr.ID{1}, nil, pubKey)},
		{name: "damaged npub", server: keys.Npub[:len(keys.Npub)-1]},
		{name: "short hex", server: keys.PubKeyHex[:62]},
		{name: "long hex", server: keys.PubKeyHex + "00"},
		{name: "not hex", server: strings.Repeat("zz", 32)},
		{name: "not a point on the curve", server: strings.Repeat("ff", 32)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			relays, got, err := ResolveRelays(t.Context(), nil, tt.server, []string{"ws://configured"}, nil, nil)
			if tt.valid {
				if err != nil || got != pubKey || !slices.Equal(relays, []string{"ws://configured"}) {
					t.Errorf("ResolveRelays returned %v, %s and %v", relays, got.Hex(), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "not a valid npub, nprofile or hex public key") {
				t.Fatalf("error = %v, want one about the server", err)
			}
			if tt.server != "" && strings.Contains(err.Error(), tt.server) {
				t.Errorf("the error shows the input, which can be a secret key: %v", err)
			}
		})
	}
}

// When it is impossible to look for the list, the caller has to know, instead of getting
// other relays.
func TestResolveRelaysLookupFails(t *testing.T) {
	closed := memrelay.New()
	closed.Close()
	tests := []struct {
		name string
		pool func(cancel context.CancelFunc) relay.Pool
		want string
	}{
		{name: "no pool", pool: func(context.CancelFunc) relay.Pool { return nil }, want: "pool is missing"},
		{name: "pool closed", pool: func(context.CancelFunc) relay.Pool { return closed }, want: "pool is closed"},
		{name: "pool closes meanwhile", pool: func(context.CancelFunc) relay.Pool {
			pool := memrelay.New()
			time.AfterFunc(time.Millisecond, func() { pool.Close() })
			return pool
		}, want: "pool was closed"},
		{name: "context ends meanwhile", pool: func(cancel context.CancelFunc) relay.Pool {
			time.AfterFunc(time.Millisecond, cancel)
			return memrelay.New()
		}, want: context.Canceled.Error()},
		{name: "context ended", pool: func(cancel context.CancelFunc) relay.Pool {
			cancel()
			return memrelay.New()
		}, want: context.Canceled.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				got, _, err := ResolveRelays(ctx, tt.pool(cancel), nostr.Generate().Public().Hex(), nil, []string{discoveryA}, []string{"ws://fallback"})
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("ResolveRelays returned %v and %v, want the error %q", got, err, tt.want)
				}
			})
		})
	}
}
