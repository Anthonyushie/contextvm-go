package relay

import (
	"container/list"
	"sync"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

// Dedup remembers the event ids seen most recently, up to a fixed number. It is
// safe for concurrent use.
//
// Only add the id of an event whose id and signature were checked. Otherwise
// anyone could send a fake event with a real id and get the real one dropped.
type Dedup struct {
	mu    sync.Mutex
	size  int
	order *list.List // of nostr.ID, most recently seen first
	byID  map[nostr.ID]*list.Element
}

// NewDedup returns a Dedup that remembers up to size ids, or core.DedupSize ids
// when size is not positive.
func NewDedup(size int) *Dedup {
	if size <= 0 {
		size = core.DedupSize
	}
	return &Dedup{size: size, order: list.New(), byID: make(map[nostr.ID]*list.Element)}
}

// Add remembers id and reports whether it was new. When full, it forgets the id
// that was seen longest ago.
func (d *Dedup) Add(id nostr.ID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	if element, ok := d.byID[id]; ok {
		d.order.MoveToFront(element)
		return false
	}
	d.byID[id] = d.order.PushFront(id)
	if d.order.Len() > d.size {
		oldest := d.order.Back()
		d.order.Remove(oldest)
		delete(d.byID, oldest.Value.(nostr.ID))
	}
	return true
}
