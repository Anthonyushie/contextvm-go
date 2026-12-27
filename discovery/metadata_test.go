package discovery

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
)

const bootstrapRelay = "ws://bootstrap"

func TestPublishRelayList(t *testing.T) {
	tests := []struct {
		name      string
		relays    []string
		bootstrap []string
		wantTags  nostr.Tags
		wantOn    []string // the relays that have the list
		wantErr   string
	}{
		{name: "one relay", relays: []string{relayA}, wantTags: nostr.Tags{{"r", relayA}}, wantOn: []string{relayA}},
		{
			name:   "several relays and a bootstrap relay",
			relays: []string{relayB, relayA}, bootstrap: []string{bootstrapRelay},
			wantTags: nostr.Tags{{"r", relayB}, {"r", relayA}},
			wantOn:   []string{relayA, relayB, bootstrapRelay},
		},
		{
			name:   "bootstrap relay that the server uses too",
			relays: []string{relayA}, bootstrap: []string{relayA, bootstrapRelay},
			wantTags: nostr.Tags{{"r", relayA}},
			wantOn:   []string{relayA, bootstrapRelay},
		},
		{
			name:     "different ways to write a url", // the tags have the one that works for every client
			relays:   []string{"ws://A/", relayA, "localhost:3334", "relay.example.com"},
			wantTags: nostr.Tags{{"r", relayA}, {"r", "ws://localhost:3334"}, {"r", "wss://relay.example.com"}},
			wantOn:   []string{relayA},
		},
		{name: "no relays", bootstrap: []string{bootstrapRelay}, wantErr: "relays is empty"},
		{name: "invalid url", relays: []string{relayA, "not a url"}, wantErr: `invalid relay url "not a url"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				key := newKey(t)
				err := PublishRelayList(t.Context(), key, pool, tt.relays, tt.bootstrap)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("PublishRelayList returned %v, want %q", err, tt.wantErr)
				}
				var on []string
				for _, url := range []string{relayA, relayB, bootstrapRelay} {
					for _, evt := range stored(t, key, pool, url) {
						on = append(on, url)
						if evt.Kind != 10002 || evt.Content != "" || !reflect.DeepEqual(evt.Tags, tt.wantTags) {
							t.Errorf("%s has %v, want a kind 10002 event with the tags %v", url, evt, tt.wantTags)
						}
					}
				}
				if !slices.Equal(on, tt.wantOn) {
					t.Errorf("the list is on %v, want %v", on, tt.wantOn)
				}
			})
		})
	}
}

func TestPublishProfile(t *testing.T) {
	tests := []struct {
		name    string
		info    core.ServerInfo
		want    string
		wantErr string
	}{
		{
			name: "everything",
			info: core.ServerInfo{Name: "My server", About: `It "echoes"`, Website: "https://example.com", Picture: "https://example.com/p.png"},
			want: `{"name":"My server","about":"It \"echoes\"","picture":"https://example.com/p.png","website":"https://example.com"}`,
		},
		{name: "only a name", info: core.ServerInfo{Name: "My server"}, want: `{"name":"My server"}`},
		{name: "nothing", wantErr: "info is empty"}, // it would clear the profile that the key has
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				key := newKey(t)
				err := PublishProfile(t.Context(), key, pool, []string{relayA, relayB}, []string{bootstrapRelay}, tt.info)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("PublishProfile returned %v, want %q", err, tt.wantErr)
				}
				for _, url := range []string{relayA, relayB, bootstrapRelay} {
					events := stored(t, key, pool, url)
					if tt.wantErr != "" {
						if len(events) != 0 {
							t.Errorf("%s has %v, want nothing", url, events)
						}
						continue
					}
					if len(events) != 1 || events[0].Kind != 0 || events[0].Content != tt.want || len(events[0].Tags) != 0 {
						t.Errorf("%s has %v, want one kind 0 event with the content %s", url, events, tt.want)
					}
				}
			})
		})
	}
}

// The newest relay list and the newest profile replace the ones before.
func TestMetadataIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		key := newKey(t)
		for _, name := range []string{"old", "new"} {
			time.Sleep(time.Minute)
			if err := PublishRelayList(t.Context(), key, pool, []string{relayA, "ws://" + name}, nil); err != nil {
				t.Fatalf("PublishRelayList: %v", err)
			}
			if err := PublishProfile(t.Context(), key, pool, []string{relayA}, nil, core.ServerInfo{Name: name}); err != nil {
				t.Fatalf("PublishProfile: %v", err)
			}
		}
		lists := stored(t, key, pool, relayA, core.KindRelayList)
		if want := (nostr.Tags{{"r", relayA}, {"r", "ws://new"}}); len(lists) != 1 || !reflect.DeepEqual(lists[0].Tags, want) {
			t.Errorf("the relay has the lists %v, want one with %v", lists, want)
		}
		profiles := stored(t, key, pool, relayA, core.KindProfile)
		if len(profiles) != 1 || profiles[0].Content != `{"name":"new"}` {
			t.Errorf("the relay has the profiles %v, want the new one", profiles)
		}
	})
}

func TestMetadataErrors(t *testing.T) {
	refusing := &testPool{Pool: memrelay.New(), before: func(context.Context, []string, nostr.Event) error { return errRefused }}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		key  nostr.Keyer
		pool relay.Pool
		want string
	}{
		{name: "no key", ctx: t.Context(), pool: memrelay.New(), want: "key is missing"},
		{name: "no pool", ctx: t.Context(), key: newKey(t), want: "pool is missing"},
		{name: "refused", ctx: t.Context(), key: newKey(t), pool: refusing, want: "refused"},
		{name: "context ended", ctx: ended, key: newKey(t), pool: memrelay.New(), want: "context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			relays := []string{relayA}
			err := PublishRelayList(tt.ctx, tt.key, tt.pool, relays, nil)
			if err == nil || !strings.HasPrefix(err.Error(), "publishing the relay list: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("PublishRelayList returned %v, want %q", err, tt.want)
			}
			err = PublishProfile(tt.ctx, tt.key, tt.pool, relays, nil, core.ServerInfo{Name: "My server"})
			if err == nil || !strings.HasPrefix(err.Error(), "publishing the profile: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("PublishProfile returned %v, want %q", err, tt.want)
			}
		})
	}
}
