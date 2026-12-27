package transport

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

// Which messages a log still knows after others have arrived.
//
// src/transport/event-dedup-cache.test.ts: "enforces maxEntries DoS backstop by evicting oldest entries
// first within the age window", "does not expire retained IDs when wall clock advances during quiet
// periods", "prunes entries once newestVerifiedCreatedAt advances past createdAt + maxAgeSeconds", "prunes
// out-of-order timestamps in exact chronological order", "does not retain already-expired skewed-clock
// events or regress watermark", "ignores duplicate adds and non-finite timestamps" and "a future-dated
// event does not advance the watermark or disable dedup"
//
// src/transport/nostr-transport-deduplication.test.ts: "server: watermark advance evicts entries older than
// RESUBSCRIBE_SINCE_GUARD_SECONDS"
func TestConformanceDedupCache_Remembers(t *testing.T) {
	const (
		window = core.DedupWindow
		year   = 365 * 24 * time.Hour
	)
	type message struct {
		id      byte
		arrives time.Duration // since the start
		created time.Duration // since the start
	}
	at := func(id byte, d time.Duration) message { return message{id: id, arrives: d, created: d} }
	tests := []struct {
		name        string
		size, limit int // with size 0 only the age counts, as in TypeScript
		messages    []message
		want        string // the ids it knows
	}{
		{name: "quiet period", limit: 10, messages: []message{at('a', 0)}, want: "a"},
		{name: "just inside the window", limit: 10, messages: []message{at('a', 0), at('b', time.Second), at('c', window)}, want: "abc"},
		{name: "just outside the window", limit: 10, messages: []message{at('a', 0), at('b', time.Second), at('c', window), at('d', window+time.Second)}, want: "bcd"},
		{
			name: "limit reached", limit: 3,
			messages: []message{at('a', 0), at('b', 1*time.Second), at('c', 2*time.Second), at('d', 3*time.Second), at('e', 4*time.Second), at('f', 5*time.Second)},
			want:     "def",
		},
		{
			name: "out of order", limit: 10,
			messages: []message{{'a', 20 * time.Minute, 20 * time.Minute}, {'b', 20 * time.Minute, 2 * time.Minute}, {'c', 20 * time.Minute, 18 * time.Minute}, {'d', 20 * time.Minute, 5 * time.Minute}, at('e', 5*time.Minute+window)},
			want:     "acde",
		},
		{
			name: "out of order, later", limit: 10,
			messages: []message{{'a', 20 * time.Minute, 20 * time.Minute}, {'b', 20 * time.Minute, 2 * time.Minute}, {'c', 20 * time.Minute, 18 * time.Minute}, {'d', 20 * time.Minute, 5 * time.Minute}, at('e', 5*time.Minute+window), at('f', 20*time.Minute+window)},
			want:     "aef",
		},
		{name: "slow clock", limit: 10, messages: []message{at('a', time.Hour), {'b', time.Hour, 0}}, want: "a"},
		{name: "slow clock, then a message from before", limit: 10, messages: []message{at('a', time.Hour), {'b', time.Hour, 0}, {'c', time.Hour, time.Hour - window}, {'d', time.Hour, time.Hour - window - time.Second}}, want: "ac"},
		{name: "from the future", limit: 10, messages: []message{at('a', 0), {'b', 0, year}, at('c', time.Second)}, want: "abc"},

		// What differs from TypeScript: exception 2 of M1 in CONFORMANCE.md.
		{name: "few messages, much later", size: 2, limit: 10, messages: []message{at('a', 0), at('b', year)}, want: "ab"},
		{name: "one more than a few, much later", size: 2, limit: 10, messages: []message{at('a', 0), at('b', year), at('c', year+window)}, want: "bc"},
		{name: "few messages, slow clock", size: 2, limit: 10, messages: []message{at('a', time.Hour), {'b', time.Hour, 0}}, want: "ab"},
		{name: "from the future, much later", limit: 10, messages: []message{{'a', 0, year}, at('b', window+time.Second)}, want: "b"},
		{name: "many from the future", limit: 2, messages: []message{{'a', 0, year}, {'b', time.Second, year}, at('c', 2*time.Second), at('d', 3*time.Second)}, want: "cd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				log := newMessageLog(tt.size, tt.limit)
				for _, m := range tt.messages {
					time.Sleep(time.Until(start.Add(m.arrives)))
					if !log.add(nostr.ID{m.id}, nostr.Timestamp(start.Add(m.created).Unix())) {
						t.Errorf("message %c is not new when it arrives", m.id)
					}
				}
				time.Sleep(3 * time.Hour) // time alone changes nothing

				var known []byte
				for id := range log.known {
					known = append(known, id[0])
				}
				slices.Sort(known)
				if string(known) != tt.want || len(log.oldest) != len(tt.want) {
					t.Errorf("knows %s and keeps the times of %d messages, want %s", known, len(log.oldest), tt.want)
				}
				for _, id := range known {
					if log.add(nostr.ID{id}, nostr.Now()) {
						t.Errorf("message %c is new again", id)
					}
				}
			})
		})
	}
}

// The limits that clients and servers use.
//
// src/transport/event-dedup-cache.test.ts: "retains >20,000 events within the 30-minute window without
// count-based eviction"
func TestConformanceDedupCache_ManyMessages(t *testing.T) {
	tests := []struct {
		name     string
		messages int
		span     time.Duration // from the first message to the last
		want     int
	}{
		{name: "45,000 in the resume window", messages: 45_000, span: core.ResumeWindow, want: 45_000},
		{name: "more than the limit", messages: core.DedupMaxSize + 1000, span: core.ResumeWindow, want: core.DedupMaxSize},
		{name: "40,000 in a year", messages: core.DedupSize, span: 365 * 24 * time.Hour, want: core.DedupSize},
		{name: "41,000 in a year", messages: core.DedupSize + 1000, span: 365 * 24 * time.Hour, want: core.DedupSize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newMessageLog(core.DedupSize, core.DedupMaxSize)
			first := time.Now().Add(-tt.span)
			for n := range tt.messages {
				createdAt := first.Add(time.Duration(float64(tt.span) * float64(n) / float64(tt.messages)))
				if !log.add(numberedID(n), nostr.Timestamp(createdAt.Unix())) {
					t.Fatalf("message %d is not new", n)
				}
			}
			if len(log.known) != tt.want || len(log.oldest) != tt.want {
				t.Errorf("knows %d messages and keeps the times of %d, want %d", len(log.known), len(log.oldest), tt.want)
			}
			if tt.messages == tt.want && !log.known[numberedID(0)] {
				t.Error("forgot the first message")
			}
			if !log.known[numberedID(tt.messages-1)] {
				t.Error("forgot the last message")
			}
		})
	}
}
