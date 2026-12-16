package server

import "sync"

// outbox 是 Member 会话的有界出站帧队列，只给 seat_update 扇出用。扇出永远
// 不能被慢节点拖住：跟不上更新的 Member 直接断开，而不是让队列无限增长；
// 断开走急切离开路径，Seat 随之释放，剩下的 Member 也会被通知到。
//
// 只有 seat_update 帧走队列。会话发给自己客户端的帧（join_accept、answer、
// pong、error）由会话自己的 goroutine 同步写：它们是请求/应答，不是扇出，
// 送达本身就是这条消息语义的一部分。
// outbox is a Member session's bounded outbound frame queue for seat_update
// fan-out. Fan-out must never block on a slow peer: a Member who cannot keep
// up is disconnected rather than allowed to grow without bound, and the
// disconnect runs the eager-leave path so their Seat is freed and the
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

// outboxLimit 是每个 Member 队列的默认深度：落后超过这个数目的
// seat_update 帧的 Member 会被断开。
// outboxLimit is the default per-Member queue depth: a Member who is more
// than this many seat_update frames behind is disconnected.
const outboxLimit = 64

func newOutbox(limit int) *outbox {
	if limit < 1 {
		limit = outboxLimit
	}
	return &outbox{limit: limit, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// push 入队一帧。队列已满或已关闭时返回 false：调用方断开 Member，而不是
// 让队列继续长。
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

// pop 取最老的一帧。队列关闭且排空后 ok 为 false。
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

// close 关闭队列：不再接受新帧，pop 把已入队的排空后才报告结束。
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

// len 报告队列里的帧数（测试断言上界用）。
// len reports the queued frame count (tests assert the bound).
func (o *outbox) len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.items)
}

// setLimit 调低队列上界，让测试不必真的造 outboxLimit 帧。setLimit
// 自己取 outbox 的锁，与并发 push 互斥。调用方不得持有 o.mu：这把锁不可重入。
// setLimit lowers the queue bound so a test can exercise overflow without
// producing outboxLimit frames. setLimit takes the outbox lock itself and
// excludes a concurrent push. The caller must not hold o.mu: the mutex is not reentrant.
func (o *outbox) setLimit(n int) {
	if n < 1 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.limit = n
}
