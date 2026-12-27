package transport

import (
	"container/heap"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

const dedupWindow = nostr.Timestamp(core.DedupWindow / time.Second)

// messageLog remembers which messages have arrived, so that each is handled once.
//
// After a lost connection, a relay sends the messages of the last core.ResumeWindow
// again. So a full log forgets only messages that are older than core.DedupWindow,
// unless it reaches its limit.
//
// It is not safe for concurrent use: only the goroutine that handles the events from
// the relays uses it.
type messageLog struct {
	size   int // how many messages it remembers, however old they are
	limit  int // how many it remembers if they are recent
	known  map[nostr.ID]bool
	oldest messageHeap     // the same messages
	newest nostr.Timestamp // time of the newest message so far, never later than now
}

func newMessageLog(size, limit int) *messageLog {
	return &messageLog{size: size, limit: limit, known: make(map[nostr.ID]bool)}
}

// add remembers a message and reports whether it was new. The id and signature of the
// message must have been checked. Otherwise a fake message could get a real one dropped.
func (l *messageLog) add(id nostr.ID, createdAt nostr.Timestamp) bool {
	if l.known[id] {
		return false
	}
	// Anyone can send messages with a time in the future. They count as sent now, so
	// they do not stay longer than others, and do not make others look old.
	createdAt = min(createdAt, nostr.Now())
	l.newest = max(l.newest, createdAt)

	l.known[id] = true
	heap.Push(&l.oldest, loggedMessage{id: id, createdAt: createdAt})
	for len(l.oldest) > l.limit || (len(l.oldest) > l.size && l.oldest[0].createdAt < l.newest-dedupWindow) {
		forgotten := heap.Pop(&l.oldest).(loggedMessage)
		delete(l.known, forgotten.id)
	}
	return true
}

type loggedMessage struct {
	id        nostr.ID
	createdAt nostr.Timestamp
}

// messageHeap implements heap.Interface. The oldest message is always at index 0.
type messageHeap []loggedMessage

func (h messageHeap) Len() int           { return len(h) }
func (h messageHeap) Less(i, j int) bool { return h[i].createdAt < h[j].createdAt }
func (h messageHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *messageHeap) Push(x any)        { *h = append(*h, x.(loggedMessage)) }

func (h *messageHeap) Pop() any {
	last := len(*h) - 1
	message := (*h)[last]
	*h = (*h)[:last]
	return message
}
