package memrelay

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

var testURLs = []string{"ws://test"}

// newEvent returns an event signed by key.
func newEvent(t *testing.T, key nostr.SecretKey, kind nostr.Kind, createdAt nostr.Timestamp, content string, tags ...nostr.Tag) nostr.Event {
	t.Helper()
	evt := nostr.Event{Kind: kind, CreatedAt: createdAt, Content: content, Tags: tags}
	if err := evt.Sign(key); err != nil {
		t.Fatalf("signing event: %v", err)
	}
	return evt
}

func publish(t *testing.T, p *Pool, urls []string, events ...nostr.Event) {
	t.Helper()
	for _, evt := range events {
		if err := p.Publish(t.Context(), urls, evt); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
}

func subscribe(t *testing.T, ctx context.Context, p *Pool, urls []string, f nostr.Filter) <-chan nostr.Event {
	t.Helper()
	events, err := p.Subscribe(ctx, urls, f)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	return events
}

// receive returns the contents of all events that are ready. Call it inside
// synctest.Test, where Wait returns once every other goroutine is idle.
func receive(events <-chan nostr.Event) []string {
	var contents []string
	for {
		synctest.Wait()
		select {
		case evt, ok := <-events:
			if !ok {
				return contents
			}
			contents = append(contents, evt.Content)
		default:
			return contents
		}
	}
}

func TestFilters(t *testing.T) {
	alice, bob := nostr.Generate(), nostr.Generate()
	toBob := nostr.Tag{"p", bob.Public().Hex()}
	toAlice := nostr.Tag{"p", alice.Public().Hex()}
	request := nostr.Tag{"e", nostr.ID{7}.Hex()}

	// Oldest first. All are of stored kinds, so each case can check both stored
	// and live events.
	events := []nostr.Event{
		newEvent(t, alice, 1059, 100, "one", toBob),
		newEvent(t, bob, 1059, 200, "two", toAlice, request),
		newEvent(t, alice, 5, 300, "three", toBob, request),
		newEvent(t, bob, 1, 400, "four"),
	}

	tests := []struct {
		name       string
		filter     nostr.Filter
		want       []string // oldest first
		wantStored []string // when the limit makes it differ from want
	}{
		{name: "empty filter", filter: nostr.Filter{}, want: []string{"one", "two", "three", "four"}},
		{name: "one kind", filter: nostr.Filter{Kinds: []nostr.Kind{1059}}, want: []string{"one", "two"}},
		{name: "two kinds", filter: nostr.Filter{Kinds: []nostr.Kind{1, 5}}, want: []string{"three", "four"}},
		{name: "author", filter: nostr.Filter{Authors: []nostr.PubKey{alice.Public()}}, want: []string{"one", "three"}},
		{name: "p tag", filter: nostr.Filter{Tags: nostr.TagMap{"p": {toBob[1]}}}, want: []string{"one", "three"}},
		{name: "either p tag", filter: nostr.Filter{Tags: nostr.TagMap{"p": {toBob[1], toAlice[1]}}}, want: []string{"one", "two", "three"}},
		{name: "e tag", filter: nostr.Filter{Tags: nostr.TagMap{"e": {request[1]}}}, want: []string{"two", "three"}},
		{name: "p and e tags", filter: nostr.Filter{Tags: nostr.TagMap{"p": {toBob[1]}, "e": {request[1]}}}, want: []string{"three"}},
		{name: "since includes its own second", filter: nostr.Filter{Since: 300}, want: []string{"three", "four"}},
		{name: "everything at once", filter: nostr.Filter{Kinds: []nostr.Kind{1059}, Authors: []nostr.PubKey{bob.Public()}, Tags: nostr.TagMap{"p": {toAlice[1]}}, Since: 150}, want: []string{"two"}},
		{name: "no match", filter: nostr.Filter{Kinds: []nostr.Kind{1}, Authors: []nostr.PubKey{alice.Public()}}},
		{name: "limit keeps the newest stored", filter: nostr.Filter{Limit: 2}, want: []string{"one", "two", "three", "four"}, wantStored: []string{"three", "four"}},
		{name: "limit zero is live only", filter: nostr.Filter{LimitZero: true}, want: []string{"one", "two", "three", "four"}, wantStored: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/live", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := New()
				sub := subscribe(t, t.Context(), p, testURLs, tt.filter)
				publish(t, p, testURLs, events...)
				if got := receive(sub); !slices.Equal(got, tt.want) {
					t.Errorf("got %q, want %q", got, tt.want)
				}
			})
		})
		t.Run(tt.name+"/stored", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				want := slices.Clone(tt.want)
				if tt.wantStored != nil {
					want = slices.Clone(tt.wantStored)
				}
				slices.Reverse(want) // stored events arrive newest first
				p := New()
				publish(t, p, testURLs, events...)
				sub := subscribe(t, t.Context(), p, testURLs, tt.filter)
				if got := receive(sub); !slices.Equal(got, want) {
					t.Errorf("got %q, want %q", got, want)
				}
			})
		})
	}
}

func TestWhatIsStored(t *testing.T) {
	alice, bob := nostr.Generate(), nostr.Generate()
	tests := []struct {
		name   string
		events []nostr.Event
		want   []string // newest first
	}{
		{name: "ephemeral message", events: []nostr.Event{newEvent(t, alice, core.KindMessage, 1, "a")}},
		{name: "ephemeral gift wrap", events: []nostr.Event{newEvent(t, alice, core.KindEphemeralGiftWrap, 1, "a")}},
		{name: "first ephemeral kind", events: []nostr.Event{newEvent(t, alice, 20000, 1, "a")}},
		{name: "last ephemeral kind", events: []nostr.Event{newEvent(t, alice, 29999, 1, "a")}},
		{name: "kind before the ephemeral range", events: []nostr.Event{newEvent(t, alice, 19999, 1, "a")}, want: []string{"a"}},
		{name: "kind after the ephemeral range", events: []nostr.Event{newEvent(t, alice, 30000, 1, "a")}, want: []string{"a"}},
		{
			name:   "gift wraps are all kept",
			events: []nostr.Event{newEvent(t, alice, core.KindGiftWrap, 1, "a"), newEvent(t, alice, core.KindGiftWrap, 2, "b")},
			want:   []string{"b", "a"},
		},
		{
			name:   "newer replaces older",
			events: []nostr.Event{newEvent(t, alice, core.KindServerAnnouncement, 1, "old"), newEvent(t, alice, core.KindServerAnnouncement, 2, "new")},
			want:   []string{"new"},
		},
		{
			name:   "older does not replace newer",
			events: []nostr.Event{newEvent(t, alice, core.KindServerAnnouncement, 2, "new"), newEvent(t, alice, core.KindServerAnnouncement, 1, "old")},
			want:   []string{"new"},
		},
		{
			name:   "replaceable per author",
			events: []nostr.Event{newEvent(t, alice, core.KindProfile, 1, "alice"), newEvent(t, bob, core.KindProfile, 2, "bob")},
			want:   []string{"bob", "alice"},
		},
		{
			name:   "replaceable per kind",
			events: []nostr.Event{newEvent(t, alice, core.KindToolsList, 1, "tools"), newEvent(t, alice, core.KindPromptsList, 2, "prompts")},
			want:   []string{"prompts", "tools"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := New()
				publish(t, p, testURLs, tt.events...)
				if got := receive(subscribe(t, t.Context(), p, testURLs, nostr.Filter{})); !slices.Equal(got, tt.want) {
					t.Errorf("got %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestReplaceableKinds(t *testing.T) {
	for _, kind := range []nostr.Kind{0, 10002, 11316, 11317, 11318, 11319, 11320} {
		if !isReplaceable(kind) {
			t.Errorf("kind %d must be replaceable", kind)
		}
	}
	for _, kind := range []nostr.Kind{1, 5, 1059, 10001, 10003, 11315, 11321, 21059, 25910} {
		if isReplaceable(kind) {
			t.Errorf("kind %d must not be replaceable", kind)
		}
	}
}

func TestReplaceableTieKeepsLowestID(t *testing.T) {
	key := nostr.Generate()
	low := newEvent(t, key, core.KindProfile, 1, "a")
	high := newEvent(t, key, core.KindProfile, 1, "b")
	if low.ID.Hex() > high.ID.Hex() {
		low, high = high, low
	}
	for _, order := range [][]nostr.Event{{low, high}, {high, low}} {
		var stored []nostr.Event
		for _, evt := range order {
			stored = store(stored, evt)
		}
		if len(stored) != 1 || stored[0].ID != low.ID {
			t.Errorf("kept %v, want only %v", stored, low)
		}
	}
}

func TestSeveralRelays(t *testing.T) {
	a, b, c := "ws://a", "ws://b", "ws://c"
	tests := []struct {
		name      string
		publish   []string
		subscribe []string
		want      []string
	}{
		{name: "same relay", publish: []string{a}, subscribe: []string{a}, want: []string{"hi"}},
		{name: "one in common", publish: []string{a, b}, subscribe: []string{b, c}, want: []string{"hi"}},
		{name: "two in common delivers once", publish: []string{a, b}, subscribe: []string{a, b}, want: []string{"hi"}},
		{name: "none in common", publish: []string{a}, subscribe: []string{b}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := New()
				live := subscribe(t, t.Context(), p, tt.subscribe, nostr.Filter{})
				evt := newEvent(t, nostr.Generate(), core.KindGiftWrap, 1, "hi")
				publish(t, p, tt.publish, evt, evt)
				if got := receive(live); !slices.Equal(got, tt.want) {
					t.Errorf("live: got %q, want %q", got, tt.want)
				}
				if got := receive(subscribe(t, t.Context(), p, tt.subscribe, nostr.Filter{})); !slices.Equal(got, tt.want) {
					t.Errorf("stored: got %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestSubscribeThenPublishDelivers(t *testing.T) {
	p := New()
	server := nostr.Generate()
	sub := subscribe(t, t.Context(), p, testURLs, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage},
		Tags:  nostr.TagMap{"p": {server.Public().Hex()}},
		Since: nostr.Now(),
	})
	want := newEvent(t, nostr.Generate(), core.KindMessage, nostr.Now(), "ping", nostr.Tag{"p", server.Public().Hex()})
	publish(t, p, testURLs, want)

	select {
	case got := <-sub:
		if got.ID != want.ID || got.Content != want.Content || !got.VerifySignature() {
			t.Errorf("got %v, want %v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the event was not delivered")
	}
}

func TestChannelCloses(t *testing.T) {
	tests := []struct {
		name string
		end  func(p *Pool, cancel context.CancelFunc)
	}{
		{name: "when ctx ends", end: func(_ *Pool, cancel context.CancelFunc) { cancel() }},
		{name: "when the pool closes", end: func(p *Pool, _ context.CancelFunc) { p.Close() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				p := New()
				sub := subscribe(t, ctx, p, testURLs, nostr.Filter{})
				publish(t, p, testURLs, newEvent(t, nostr.Generate(), core.KindMessage, 1, "unread"))

				tt.end(p, cancel)
				for range sub {
					// Drain until the channel is closed.
				}
				synctest.Wait()
				if len(p.subs) != 0 {
					t.Errorf("the pool still holds %d subscriptions", len(p.subs))
				}
			})
		})
	}
}

func TestErrors(t *testing.T) {
	good := newEvent(t, nostr.Generate(), core.KindMessage, 1, "good")
	wrongID := good
	wrongID.ID[0]++
	wrongSig := good
	wrongSig.Sig[0]++
	edited := good
	edited.Content = "edited"
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	closed := New()
	closed.Close()

	tests := []struct {
		name string
		call func() error
	}{
		{name: "publish with a wrong id", call: func() error { return New().Publish(t.Context(), testURLs, wrongID) }},
		{name: "publish with a wrong signature", call: func() error { return New().Publish(t.Context(), testURLs, wrongSig) }},
		{name: "publish with edited content", call: func() error { return New().Publish(t.Context(), testURLs, edited) }},
		{name: "publish without urls", call: func() error { return New().Publish(t.Context(), nil, good) }},
		{name: "publish after ctx ended", call: func() error { return New().Publish(ended, testURLs, good) }},
		{name: "publish after Close", call: func() error { return closed.Publish(t.Context(), testURLs, good) }},
		{name: "subscribe without urls", call: func() error { _, err := New().Subscribe(t.Context(), nil, nostr.Filter{}); return err }},
		{name: "subscribe after ctx ended", call: func() error { _, err := New().Subscribe(ended, testURLs, nostr.Filter{}); return err }},
		{name: "subscribe after Close", call: func() error { _, err := closed.Subscribe(t.Context(), testURLs, nostr.Filter{}); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.call() == nil {
				t.Error("got no error")
			}
		})
	}
}

func TestConcurrentPublishers(t *testing.T) {
	const publishers, perPublisher = 8, 40
	p := New()
	complete := subscribe(t, t.Context(), p, testURLs, nostr.Filter{})

	var wg sync.WaitGroup
	for i := range publishers {
		wg.Go(func() {
			key := nostr.Generate()
			for j := range perPublisher {
				evt := nostr.Event{Kind: core.KindMessage, CreatedAt: nostr.Now(), Content: strconv.Itoa(i*perPublisher + j)}
				if err := evt.Sign(key); err != nil {
					t.Errorf("signing event: %v", err)
					return
				}
				if err := p.Publish(t.Context(), testURLs, evt); err != nil {
					t.Errorf("Publish: %v", err)
					return
				}
			}
		})
	}
	// Subscribers that leave while events arrive must not block the publishers.
	for range publishers {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			events, err := p.Subscribe(ctx, testURLs, nostr.Filter{})
			if err != nil {
				t.Errorf("Subscribe: %v", err)
				return
			}
			<-events
		})
	}

	got := make(map[string]bool)
	for range publishers * perPublisher {
		select {
		case evt := <-complete:
			got[evt.Content] = true
		case <-time.After(10 * time.Second):
			t.Fatalf("received only %d events", len(got))
		}
	}
	if len(got) != publishers*perPublisher {
		t.Errorf("received %d different events, want %d", len(got), publishers*perPublisher)
	}
	p.Close() // also ends subscribers that came too late to receive anything
	wg.Wait()
}
