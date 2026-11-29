package main

import "sync"

// outbox is a Member session's bounded outbound frame queue for seat_update
// fan-out. Fan-out must never block on a slow peer: a Member who cannot keep
// up is disconnected rather than allowed to grow without bound (ticket 06),
// and the disconnect runs the eager-leave path so their Seat is freed and the
// remaining Members are told.
//
// Only seat_update frames go through the queue. The frames a session sends to
// its own client (join_accept, answer, pong, error) are written synchronously
// by the session's own goroutine: they are request/response, not fan-out, and
// their delivery is part of the message's meaning.
type outbox struct {
	mu    sync.Mutex
	items []any
	limit int
	shut  bool
	wake  chan struct{}
	done  chan struct{}
}

// outboxLimit is the default per-Member queue depth: a Member who is more
// than this many seat_update frames behind is disconnected.
const outboxLimit = 64

func newOutbox(limit int) *outbox {
	if limit < 1 {
		limit = outboxLimit
	}
	return &outbox{limit: limit, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// push enqueues one frame. It returns false when the queue is full or already
// shut: the caller disconnects the Member instead of growing the queue.
func (o *outbox) push(v any) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.shut || len(o.items) >= o.limit {
		return false
	}
	o.items = append(o.items, v)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return true
}

// pop takes the oldest frame. ok is false once the outbox is shut and drained.
func (o *outbox) pop() (any, bool) {
	for {
		o.mu.Lock()
		if len(o.items) > 0 {
			v := o.items[0]
			o.items = o.items[1:]
			o.mu.Unlock()
			return v, true
		}
		if o.shut {
			o.mu.Unlock()
			return nil, false
		}
		o.mu.Unlock()
		select {
		case <-o.wake:
		case <-o.done:
		}
	}
}

// close shuts the outbox: no further frames are accepted and pop drains what
// is already queued before reporting done.
func (o *outbox) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.shut {
		return
	}
	o.shut = true
	close(o.done)
}

// len reports the queued frame count (tests assert the bound).
func (o *outbox) len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.items)
}

// setLimit lowers the queue bound, so a test can exercise overflow without
// producing outboxLimit frames. Called under the outbox's own lock, so it is
// safe against a concurrent push.
func (o *outbox) setLimit(n int) {
	if n < 1 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.limit = n
}
