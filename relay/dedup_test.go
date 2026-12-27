package relay

import (
	"sync"
	"sync/atomic"
	"testing"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

func TestDedupAdd(t *testing.T) {
	a, b, c := nostr.ID{1}, nostr.ID{2}, nostr.ID{3}

	type step struct {
		id      nostr.ID
		wantNew bool
	}
	tests := []struct {
		name  string
		size  int
		steps []step
	}{
		{name: "a repeat is not new", size: 2, steps: []step{{a, true}, {a, false}, {b, true}, {a, false}}},
		{name: "the oldest id is forgotten", size: 2, steps: []step{{a, true}, {b, true}, {c, true}, {b, false}, {c, false}, {a, true}}},
		{name: "a repeat makes an id recent again", size: 2, steps: []step{{a, true}, {b, true}, {a, false}, {c, true}, {a, false}, {b, true}}},
		{name: "size one", size: 1, steps: []step{{a, true}, {a, false}, {b, true}, {a, true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDedup(tt.size)
			for i, s := range tt.steps {
				if got := d.Add(s.id); got != s.wantNew {
					t.Fatalf("step %d: Add(%x) = %v, want %v", i, s.id[0], got, s.wantNew)
				}
			}
		})
	}
}

func TestDedupStaysBounded(t *testing.T) {
	tests := []struct {
		name string
		size int
		want int
	}{
		{name: "default size", size: 0, want: core.DedupSize},
		{name: "negative size", size: -1, want: core.DedupSize},
		{name: "custom size", size: 10, want: 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDedup(tt.size)
			for i := range tt.want + 100 {
				d.Add(nostr.ID{byte(i), byte(i >> 8), byte(i >> 16)})
			}
			if len(d.byID) != tt.want || d.order.Len() != tt.want {
				t.Errorf("holds %d ids in the map and %d in the list, want %d", len(d.byID), d.order.Len(), tt.want)
			}
		})
	}
}

func TestDedupConcurrentAdd(t *testing.T) {
	const ids, workers = 500, 8
	d := NewDedup(ids)
	var added atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range ids {
				if d.Add(nostr.ID{byte(i), byte(i >> 8)}) {
					added.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if got := added.Load(); got != ids {
		t.Errorf("%d adds reported a new id, want %d", got, ids)
	}
}
