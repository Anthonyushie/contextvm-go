package discovery

import (
	"context"
	"reflect"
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
			if err := PublishProfile(t.Context(), key, pool, []string{relayA}, nil, core.ServerInfo{Name: name}, nil); err != nil {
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
			err = PublishProfile(tt.ctx, tt.key, tt.pool, relays, nil, core.ServerInfo{Name: "My server"}, nil)
			if err == nil || !strings.HasPrefix(err.Error(), "publishing the profile: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("PublishProfile returned %v, want %q", err, tt.want)
			}
		})
	}
}
