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

// slowLookup is a pool whose Subscribe takes some time.
type slowLookup struct {
	relay.Pool
	delay time.Duration
}

func (p slowLookup) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	time.Sleep(p.delay)
	return p.Pool.Subscribe(ctx, urls, f)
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
