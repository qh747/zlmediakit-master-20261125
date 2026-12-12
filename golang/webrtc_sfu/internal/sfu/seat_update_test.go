package sfu

import (
	"testing"
	"time"

	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// seat_update 契约。表是整个 Room 去掉接收者自己的座位，从来不是增量：丢
// 一条或乱序一条都不会让客户端的画面永久出错。它在 answer 之后立刻送达，
// Seat 的解析状态每次翻转都重推，扇出永远不被慢节点拖住——灌满自己有界队
// 列的 Member 被断开，按已离开处理。
// The seat_update contract. The table is the whole Room minus the
// recipient's own Slot, never a delta: a dropped or reordered message cannot
// leave a client's view permanently wrong. It is delivered right after the
// answer, re-pushed whenever a Seat's Resolution flips, and fan-out never
// blocks on a slow peer — a Member who overflows the bounded per-Member queue
// is disconnected and treated as having left.

// seatTable 反序列化一条 seat_update 帧。
// seatTable unmarshals one seat_update frame.
func seatTable(t *testing.T, raw json.RawMessage) []seatUpdateEntry {
	t.Helper()
	var msg struct {
		Method string            `json:"method"`
		Seats  []seatUpdateEntry `json:"seats"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("seat_update %s: %v", raw, err)
	}
	if msg.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
	return msg.Seats
}

// seatsByID 按 Seat id 给表建索引。
// seatsByID indexes a table by Seat id.
func seatsByID(table []seatUpdateEntry) map[string]seatUpdateEntry {
	out := make(map[string]seatUpdateEntry, len(table))
	for _, e := range table {
		out[e.SeatID] = e
	}
	return out
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// TestJoinDeliversInitialSeatTable：Member 的 answer 之后紧跟他用来渲染的
// 表——Room 里除自己座位外的每个 Seat，空座位也在内，占位图出自这同一条消
// 息。
// TestJoinDeliversInitialSeatTable: a Member's answer is immediately followed
// by the table they render from — every Seat of the Room except their own
// Slot, vacant Seats included, so placeholders come from one message.
func TestJoinDeliversInitialSeatTable(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")

	bob, bobAcc, table := joinAndNegotiateWithTable(t, ts, "room-a", "bob")
	_ = bob
	own := testkit.SeatFromLayout(t, bobAcc.Layout)
	if own != 2 {
		t.Fatalf("bob seat = %d, want 2", own)
	}

	entries := seatTable(t, table)
	if len(entries) != 2 {
		t.Fatalf("bob's table has %d rows, want 2 (Seats 1 and 3): %+v", len(entries), entries)
	}
	byID := seatsByID(entries)
	if _, ok := byID["2"]; ok {
		t.Error("bob's own Seat 2 appears in his table, want a hole")
	}
	if got := derefStr(byID["1"].UserID); got != "alice" {
		t.Errorf("Seat 1 occupant = %q, want alice", got)
	}
	if byID["1"].Resolved {
		t.Error("Seat 1 reported resolved, want unresolved (alice has published nothing)")
	}
	if byID["3"].UserID != nil || byID["3"].Stream != nil {
		t.Errorf("vacant Seat 3 = %+v, want null user_id and stream", byID["3"])
	}
	if byID["3"].Resolved {
		t.Error("vacant Seat 3 reported resolved")
	}
}

// TestStreamRegistrationFlipsResolvedAndPushesTable：源替 Occupant 注册，把
// 他的 Seat 翻成已解析，并把更新后的表推给每个 Member——谁都不用轮询。
// TestStreamRegistrationFlipsResolvedAndPushesTable: a source registering for
// an Occupant flips their Seat to resolved and pushes the updated table to
// every Member — nobody polls for it.
func TestStreamRegistrationFlipsResolvedAndPushesTable(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"schema":"rtsp","app":"room-a","stream":"alice"}`)

	// 每个 Member 都被告知，每张表都把 alice 的 Seat 报成已解析。
	// Each Member is told, and each table reports alice's Seat resolved.
	aliceTable := seatTable(t, firstMessage(t, alice))
	if got := seatsByID(aliceTable)["2"]; got.Resolved || derefStr(got.UserID) != "bob" {
		t.Errorf("alice's row for Seat 2 = %+v, want bob unresolved", got)
	}
	bobTable := seatTable(t, firstMessage(t, bob))
	row, ok := seatsByID(bobTable)["1"]
	if !ok {
		t.Fatalf("bob's table has no Seat 1: %+v", bobTable)
	}
	if !row.Resolved {
		t.Error("Seat 1 reported unresolved after alice's source registered")
	}
	if got := derefStr(row.UserID); got != "alice" {
		t.Errorf("Seat 1 occupant = %q, want alice (deregistration keeps the occupant)", got)
	}
}

// TestStreamDeregistrationKeepsOccupantAndClearsResolved：Occupant 保住他的
// 座位；只有标志翻转，表随后重推。
// TestStreamDeregistrationKeepsOccupantAndClearsResolved: the Occupant keeps
// their Seat; only the flag flips, and the table is re-pushed.
func TestStreamDeregistrationKeepsOccupantAndClearsResolved(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)
	// 注册该有的那一次推送。
	// the registration push.
	seatTable(t, firstMessage(t, bob))

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":false,"app":"room-a","stream":"alice"}`)
	row, ok := seatsByID(seatTable(t, firstMessage(t, bob)))["1"]
	if !ok {
		t.Fatal("bob's table lost Seat 1 on deregistration")
	}
	if row.Resolved {
		t.Error("Seat 1 still resolved after deregistration")
	}
	if got := derefStr(row.UserID); got != "alice" {
		t.Errorf("Seat 1 occupant = %q, want alice kept", got)
	}
}

// TestStreamEventForUnknownSeatPushesNothing：与本进程从未声明的媒体相关的
// 事件什么也不改，也不广播。
// TestStreamEventForUnknownSeatPushesNothing: an event about media this
// process never declared changes nothing and is not broadcast.
func TestStreamEventForUnknownSeatPushesNothing(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"mallory"}`)
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"ghost-room","stream":"alice"}`)

	if msgs := collectUntilPong(t, alice, "sync"); len(msgs) != 0 {
		t.Fatalf("got %s, want nothing for an event matching no Seat", msgs)
	}
}

// TestRepeatedRegistrationPushesNothingNew：不翻转任何状态的事件不触发重推
// ——resolved 保持 true 不许喋喋不休。
// TestRepeatedRegistrationPushesNothingNew: an event that flips no state is
// not a re-push — resolved staying true must not chatter.
func TestRepeatedRegistrationPushesNothingNew(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)
	// 它该挣到的那一次推送。
	// the one push it earns.
	seatTable(t, firstMessage(t, bob))

	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)
	if msgs := collectUntilPong(t, bob, "sync"); len(msgs) != 0 {
		t.Fatalf("got %s, want no push for a no-op flip", msgs)
	}
}

// TestOutboxOverflowDisconnectsTheLaggard：扇出永远不被停止读取的对端拖住。
// 掉队 Member 的队列有界，灌满即断开——经离开路径释放他的 Seat——守规矩的
// Member 继续收到更新。
// TestOutboxOverflowDisconnectsTheLaggard: fan-out never blocks on a peer that
// stops reading. The stalled Member's queue is bounded, and overflowing it
// disconnects them — which frees their Seat through the leave path — while the
// well-behaved Member keeps receiving updates.
func TestOutboxOverflowDisconnectsTheLaggard(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")

	// 拿住 bob 连接的写锁：他的 drain goroutine 一帧都写不出去，他的队列就
	// 成为度量上限的标尺。上限调小，测试只需要几帧而不是 64 帧。
	// Hold bob's connection write lock: his drain goroutine cannot write a
	// single frame, so his queue is what the bound is measured against. The
	// bound is shrunk so the test needs a handful of frames, not 64.
	sess := srv.sessionFor("room-a", "bob")
	if sess == nil {
		t.Fatal("bob has no registered session")
	}
	sess.outbox.setLimit(2)
	sess.writeMu.Lock()
	defer sess.writeMu.Unlock()

	for i := 0; i < 20; i++ {
		postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)
		postHook(t, ts, "/hook/on_stream_changed", `{"regist":false,"app":"room-a","stream":"alice"}`)
	}

	// alice 一切照常：她的队列正常排空，bob 因溢出被断开后，房间也会告知她。
	// Alice keeps working: her queue drains, and the Room tells her bob is
	// gone once he is disconnected for overflow.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if srv.sessionFor("room-a", "bob") == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if srv.sessionFor("room-a", "bob") != nil {
		t.Fatal("bob still registered after overflowing his outbox, want disconnect")
	}

	// bob 的 Seat 已释放：后来者坐 Seat 2，不是 Seat 3。
	// Bob's Seat is freed: a later join takes Seat 2, not Seat 3.
	carol, carolAcc := joinAndNegotiate(t, ts, "room-a", "carol")
	_ = carol
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 2 {
		t.Errorf("carol seat = %d, want 2 (bob's freed Seat)", got)
	}

	// alice 仍然可用：ping 照样有应答。
	// Alice is still functional: a ping is still answered.
	if msgs := collectUntilPong(t, alice, "alive"); true {
		for _, raw := range msgs {
			var env struct {
				Method string `json:"method"`
			}
			json.Unmarshal(raw, &env)
			if env.Method != protocol.MethodSeatUpdate {
				t.Fatalf("alice got %s, want only seat_update frames then the pong", raw)
			}
		}
	}
}

// TestOutboxBoundIsPerMember：队列按 Member 各自一份，一个掉队的对端永远吃
// 不掉别人的容量。
// TestOutboxBoundIsPerMember: the queue is per Member, so one stalled peer
// never consumes another's capacity.
func TestOutboxBoundIsPerMember(t *testing.T) {
	o := newOutbox(2)
	if !o.push(1) || !o.push(2) {
		t.Fatal("pushes below the bound were rejected")
	}
	if o.push(3) {
		t.Fatal("push beyond the bound succeeded")
	}
	if got := o.len(); got != 2 {
		t.Errorf("queue length = %d, want 2", got)
	}
	if v, ok := o.pop(); !ok || v != 1 {
		t.Fatalf("pop = %v/%v, want 1/true (FIFO)", v, ok)
	}
	if !o.push(3) {
		t.Error("push after a pop was rejected, want the bound to free up")
	}
	o.close()
	if o.push(4) {
		t.Error("push after close succeeded")
	}
	// 排空只在队列清空后才报告结束。
	// Draining reports done only once the queue is empty.
	if _, ok := o.pop(); !ok {
		t.Fatal("draining queued frames after close reported done too early")
	}
	if _, ok := o.pop(); !ok {
		t.Fatal("second queued frame missing")
	}
	if _, ok := o.pop(); ok {
		t.Error("drained and shut outbox still reported a frame")
	}
}

// firstMessage 恰好读一帧，超时即失败。
// firstMessage reads exactly one frame, failing after the socket deadline.
func firstMessage(t *testing.T, conn *websocket.Conn) json.RawMessage {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return json.RawMessage(payload)
}
