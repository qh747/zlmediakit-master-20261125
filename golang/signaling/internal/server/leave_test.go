package server

import (
	"testing"

	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
	"net/http/httptest"
)

// 急切离开事务：一次离开——显式 leave 或 WebSocket 断掉——走的是同一条路。
// 离开 Member 的传输凭入会时留下的 id 与 token 从媒体面删除，Seat 释放，每
// 个留下 Member 的整表带着「被释放 Seat 声明清空」重推，更新后的表经 WS 到
// 达每个留下的人。媒体面失败既拦不住 Seat 释放，也拦不住留下的人收到更新。
// The eager-leave transaction: a departure — an explicit leave or the
// WebSocket dying — goes through one and the same path. The departed
// Member's transport is deleted from the media plane with the id and token
// retained at join, the Seat is freed, every remaining Member's whole table is
// re-pushed with the freed Seat's declaration cleared, and the updated table
// reaches every remaining Member over WS. A media-plane failure never blocks
// the Seat from being freed nor the remaining Members from being updated.

// joinAndNegotiate 把一个 Member 从入会带到 answer 送达，他的传输凭据就此留
// 下、表也就此绑定。假媒体面按协商调用自动编号，第 N 个协商的 Member 拿
// transport-N。answer 后的 seat_update（客户端渲染用的那张表）在这里被消
// 费掉，调用方就能对齐到他关心的下一帧；joinAndNegotiateWithTable 会把它
// 返回出来。
// joinAndNegotiate drives one Member through join + offer to a delivered
// answer, so their transport credentials are retained and their table bound.
// The fake auto-numbers transports per negotiate call, so the Nth Member to
// negotiate holds transport-N. The post-answer seat_update (the table the
// client renders from) is consumed here so callers can sync on the next frame
// they care about; joinAndNegotiateWithTable returns it.
func joinAndNegotiate(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, protocol.JoinAccept) {
	conn, acc, _ := joinAndNegotiateWithTable(t, ts, roomID, userID)
	return conn, acc
}

// joinAndNegotiateWithTable 是 joinAndNegotiate 再加该 Member 收到的那帧
// answer 后 seat_update。
// joinAndNegotiateWithTable is joinAndNegotiate plus the post-answer
// seat_update frame the Member received.
func joinAndNegotiateWithTable(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, protocol.JoinAccept, json.RawMessage) {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", roomID, userID))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("%s got %+v, want join_accept", userID, acc)
	}
	writeMsg(t, conn, offerMsg("tx-"+userID, testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("%s got %+v, want answer", userID, ans)
	}
	var table json.RawMessage
	readMsg(t, conn, &table)
	assertSeatUpdateMethod(t, table)
	return conn, acc, table
}

// assertSeatUpdateMethod 断言这帧是 seat_update，否则测试失败。
// assertSeatUpdateMethod fails unless the frame is a seat_update.
func assertSeatUpdateMethod(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var env struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("frame %s is not JSON: %v", raw, err)
	}
	if env.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
}

func TestLeaveDeletesTransportAndClearsFreedSeatDeclaration(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")
	joinAndNegotiate(t, ts, "room-a", "carol")

	// 先排干更早入会推给 alice 的表，再对齐她的离开。
	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (1 delete + 2 rebinds): %+v", len(reqs), reqs)
	}

	// 离开删除的恰好是入会时留下凭据的那条传输，且发生在任何人重绑之前。
	// The departure deletes exactly the transport whose credentials were
	// retained at join, before anyone is re-bound.
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// 每个留下 Member 的整表按 Seat 顺序推送，alice 释放的 Seat 1 以清空声明
	// （行还在、rtp_id 为空）携带而不是删行——媒体面就此不再读她的源——其余
	// 座位各自的 Occupant 原样保留。
	// Every remaining Member's whole table is pushed, in Seat order, with
	// alice's freed Seat 1 carried as a cleared declaration (present, empty
	// rtp_id) rather than dropped — so the media plane stops reading her
	// source — and every other Seat keeps its Occupant.
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":"carol","stream":"carol"},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[2], `{"id":"transport-3","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":"bob","stream":"bob"},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
}

func TestLeaveBroadcastsSeatUpdateToRemainingMembers(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")

	collectUntilPong(t, alice, "pre-leave")
	// 更早的每次入会都向当时已在房间的人推过表；先排干那些，下面的断言看
	// 到的才是离开的扇出。
	// Every earlier join pushed a table to the Members already in the Room;
	// drain those first so the assertions below see only the leave's fan-out.
	collectUntilPong(t, bob, "pre-bob")
	collectUntilPong(t, carol, "pre-carol")
	leaveAndSync(t, alice)

	// bob 坐 Seat 2：他的表覆盖 Seat 1 与 3——永远不含自己的座位。alice 释放
	// 的 Seat 1 空置且未解析；carol 仍坐 3。
	// bob holds Seat 2: his table covers Seats 1 and 3 — never his own Slot.
	// alice's freed Seat 1 is vacant and unresolved; carol still holds 3.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages before the pong, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	fakeplane.JSONEqual(t, bobMsgs[0], `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"3","user_id":"carol","stream":"carol","resolved":false}
	]}`)

	// carol 坐 Seat 3：她的表覆盖 Seat 1 与 2，bob 在 2。
	// carol holds Seat 3: her table covers Seats 1 and 2, bob on 2.
	carolMsgs := collectUntilPong(t, carol, "sync-carol")
	if len(carolMsgs) != 1 {
		t.Fatalf("carol got %d messages before the pong, want exactly 1 seat_update: %s", len(carolMsgs), carolMsgs)
	}
	fakeplane.JSONEqual(t, carolMsgs[0], `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"2","user_id":"bob","stream":"bob","resolved":false}
	]}`)

	// 离开者拿不到 leave 应答，也拿不到表。
	// The departing Member gets no leave response and no table.
	if msgs := collectUntilPong(t, alice, "sync-alice"); len(msgs) != 0 {
		t.Fatalf("alice got %s after leaving, want nothing", msgs)
	}
}

func TestLeaveDeleteFailureStillFreesSeatAndUpdatesMembers(t *testing.T) {
	fake := fakeplane.New(t)
	// delete_webrtc 失败不得拦住离开。
	// a delete_webrtc failure must not block the departure.
	fake.DeleteStatus = 500
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	// 先排干更早入会推给 alice 的表，再对齐她的离开。
	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	// 删除用留下的凭据尝试过了；它的失败对离开毫无影响。
	// The deletion was attempted with the retained credentials; its failure
	// changes nothing about the departure.
	reqs := fake.Requests()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 {
		t.Fatalf("got %d deletes, want exactly 1 attempt: %+v", len(deletes), deletes)
	}
	if q := deletes[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// 留下的 Member 仍被更新：媒体面仍拿到清空后的整表……
	// The remaining Member is still updated: the media plane still gets the
	// cleared whole table ...
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1 (the delete failure must not skip it): %+v", len(binds), binds)
	}
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
	// ……客户端也仍拿到更新后的表。
	// ... and the client still gets the updated table.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	fakeplane.JSONEqual(t, bobMsgs[0], `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)

	// 座位也释放了：下一次入会就坐进去。
	// And the Seat was freed: the next join lands in it.
	dave := dialWS(t, ts)
	writeMsg(t, dave, joinMsg("", "room-a", "dave"))
	var daveAcc protocol.JoinAccept
	readMsg(t, dave, &daveAcc)
	if daveAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("dave got %+v, want join_accept despite the delete failure", daveAcc)
	}
	if got := testkit.SeatFromLayout(t, daveAcc.Layout); got != 1 {
		t.Errorf("dave seat = %d, want 1 (freed despite the failed deletion)", got)
	}
}

func TestSecondLeaveIsNoOp(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")

	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-"+name)
	}
	collectUntilPong(t, alice, "pre-alice")
	leaveAndSync(t, alice)
	fake.ResetRequests()

	// 同一 Member 的第二次 leave 被忽略：不删、不重绑、不给任何人第二次更
	// 新。
	// A second leave for the same Member is ignored: no deletion, no
	// re-bind, no second update to anyone.
	leaveAndSync(t, alice)
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("a repeated leave hit the media plane, want a no-op: %+v", reqs)
	}
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		msgs := collectUntilPong(t, conn, "sync-"+name+"-2")
		if len(msgs) != 1 {
			t.Fatalf("%s got %d messages, want exactly the one seat_update from the first leave: %s", name, len(msgs), msgs)
		}
	}

	// 座位恰好释放了一次：再进一人装得下，再进一人就拒。
	// The Seat was freed exactly once: one more Member fits, one more does
	// not.
	dave := dialWS(t, ts)
	writeMsg(t, dave, joinMsg("", "room-a", "dave"))
	var daveAcc protocol.JoinAccept
	readMsg(t, dave, &daveAcc)
	if got := testkit.SeatFromLayout(t, daveAcc.Layout); got != 1 {
		t.Fatalf("dave seat = %d, want 1", got)
	}
	eve := dialWS(t, ts)
	writeMsg(t, eve, joinMsg("", "room-a", "eve"))
	var eveRej protocol.JoinReject
	readMsg(t, eve, &eveRej)
	if eveRej.Method != protocol.MethodJoinReject || eveRej.Code != protocol.ErrCodeRoomFull {
		t.Fatalf("eve got %+v, want join_reject %s (only one Seat was freed)", eveRej, protocol.ErrCodeRoomFull)
	}
}

func TestWebSocketDeathGoesThroughTheSameLeavePath(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	fake.ResetRequests()
	// 连接没发 leave 就死了：服务端看到的就是这些。离开必须走完全相同的路
	// ——同样的删除、同样的清空表、同样的 seat_update。
	// The connection dies without a leave message: that is all the server
	// sees. The departure must go through the very same path — same
	// deletion, same cleared table, same seat_update.
	alice.Close()

	// 离开在 bob 那边表现为与显式 leave 相同的 seat_update（服务端异步察觉
	// 死连接；读取阻塞到更新到达为止）。
	// The departure surfaces at bob as the same seat_update an explicit
	// leave produces (the server notices the dead connection asynchronously;
	// the read blocks until the update arrives).
	var raw json.RawMessage
	readMsg(t, bob, &raw)
	fakeplane.JSONEqual(t, raw, `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)
	if msgs := collectUntilPong(t, bob, "sync-bob"); len(msgs) != 0 {
		t.Fatalf("bob got %s after the seat_update, want nothing else", msgs)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 (1 delete + 1 rebind): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
}

func TestLastLeaveDestroysRoomAndDeletesTransport(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")

	// 先排干更早入会推给 alice 的表，再对齐她的离开。
	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	// 最后一名 Member 的传输照删不误——但没人被重绑或更新，因为 Room 已经
	// 没了。
	// The last Member's transport is deleted like any other — and nobody is
	// re-bound or updated, because the Room is gone.
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1 (just the delete): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// Room 被销毁：之后对同一 room_id 的入会在最低号座位上开一个全新的
	// Room。
	// The Room is destroyed: a later join to the same room_id starts a
	// fresh Room at the lowest Seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("bob got %+v, want join_accept in a fresh room", bobAcc)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1 (fresh room)", got)
	}
}

func TestFreedSeatReusedBeforeHigherFreeSeat(t *testing.T) {
	ts := newTestServer(t, func(c *config.Config) { c.MaxPeers = 3 })

	// joinSeat 让一个 Member 入会，并报出他的 Layout 揭示的座位。
	// joinSeat joins one Member and reports the Seat their Layout reveals.
	joinSeat := func(userID string) (*websocket.Conn, int) {
		conn := dialWS(t, ts)
		writeMsg(t, conn, joinMsg("", "room-a", userID))
		var acc protocol.JoinAccept
		readMsg(t, conn, &acc)
		if acc.Method != protocol.MethodJoinAccept {
			t.Fatalf("%s got %+v, want join_accept", userID, acc)
		}
		return conn, testkit.SeatFromLayout(t, acc.Layout)
	}

	if _, got := joinSeat("alice"); got != 1 {
		t.Fatalf("alice seat = %d, want 1", got)
	}
	bob, got := joinSeat("bob")
	if got != 2 {
		t.Fatalf("bob seat = %d, want 2", got)
	}
	carol, got := joinSeat("carol")
	if got != 3 {
		t.Fatalf("carol seat = %d, want 3", got)
	}

	// 先离开 Seat 3 再离开 Seat 2，两个座位都空着，下一次入会必须拿更低
	// 的那个——不是先释放的，也不是号最大的。
	// Leave Seats 3 and then 2, so two Seats are free and the next join
	// must take the lower one — not the first freed, not the highest.
	leaveAndSync(t, carol)
	// carol 的离开在 bob 那里留了一条待读的 seat_update；先排干（顺带断言）
	// 它，bob 自己的离开才能对齐到他的 pong。
	// carol's departure left one seat_update pending on bob; drain it (and
	// assert it) before bob's own leave syncs on its pong.
	if msgs := collectUntilPong(t, bob, "drain-bob"); len(msgs) != 1 {
		t.Fatalf("bob got %d messages from carol's leave, want 1: %s", len(msgs), msgs)
	}
	leaveAndSync(t, bob)

	if _, got := joinSeat("dave"); got != 2 {
		t.Errorf("dave seat = %d, want 2 (the lower of two free Seats)", got)
	}
	if _, got := joinSeat("eve"); got != 3 {
		t.Errorf("eve seat = %d, want 3", got)
	}
}

// assertDeletePair 检查请求日志里恰有两条 delete_webrtc，分别带着给定 id/token，
// 并返回这两条在日志里的位置。
// assertDeletePair checks the request log holds exactly two delete_webrtc calls
// carrying the given id/token pairs, and returns their indices.
func assertDeletePair(t *testing.T, reqs []fakeplane.Request, want [][2]string) []int {
	t.Helper()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != len(want) {
		t.Fatalf("got %d deletes, want %d: %+v", len(deletes), len(want), deletes)
	}
	got := map[[2]string]bool{}
	positions := map[[2]string]int{}
	for i, r := range reqs {
		if r.Method != "DELETE" || r.Path != "/index/api/delete_webrtc" {
			continue
		}
		q := r.Query
		key := [2]string{q.Get("id"), q.Get("token")}
		got[key] = true
		positions[key] = i
	}
	out := make([]int, 0, len(want))
	for _, pair := range want {
		if !got[pair] {
			t.Errorf("missing delete for id=%s token=%s; got %+v", pair[0], pair[1], deletes)
			continue
		}
		out = append(out, positions[pair])
	}
	return out
}

func TestShareLeaveDeletesBothTransportsClearsSlotAndRebinds(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-alice")
	collectUntilPong(t, bob, "drain-bob")

	// alice 先占住共享槽并协商出 transport-3，bob 观看。
	// alice takes the share slot and negotiates transport-3 while bob watches.
	writeMsg(t, alice, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-3" {
		t.Fatalf("alice share_start got %+v, want share_answer transport-3", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	fake.ResetRequests()
	leaveAndSync(t, alice)

	// 会议传输 transport-1 与共享传输 transport-3 都要用各自凭据删除。
	// Both the meeting transport-1 and the share transport-3 are deleted
	// with their own credentials.
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (2 deletes + 1 rebind): %+v", len(reqs), reqs)
	}
	assertDeletePair(t, reqs, [][2]string{
		{"transport-1", "token-1"},
		{"transport-3", "token-3"},
	})
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1 for bob: %+v", len(binds), binds)
	}
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)

	// bob 收到带新 Host、没有 share_user_id 的快照；共享槽已空。
	// bob gets the snapshot with the new Host and no share_user_id; the slot is free.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages after alice left, want 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	fakeplane.JSONEqual(t, bobMsgs[0], `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"3","user_id":null,"stream":null,"resolved":false}
	]}`)
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after alice left = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share publish still allowed after alice left")
	}

	// 重复 leave 幂等：不再碰媒体面，也不再广播。
	// A repeated leave is idempotent: no more media calls and no more broadcasts.
	fake.ResetRequests()
	leaveAndSync(t, alice)
	if again := fake.Requests(); len(again) != 0 {
		t.Fatalf("repeated leave hit the media plane, want no-op: %+v", again)
	}
	if msgs := collectUntilPong(t, bob, "sync-bob-repeat"); len(msgs) != 0 {
		t.Fatalf("repeated leave broadcast %s, want nothing", msgs)
	}

	// 槽空出来了：bob 可以开始新的共享。
	// The slot is free: bob can start a new share.
	fake.ResetRequests()
	writeMsg(t, bob, shareOfferMsg("tx-bob-share", shareOfferSDP()))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodShareAnswer || bobAns.TransportID != "transport-4" {
		t.Fatalf("bob share_start after alice left got %+v, want share_answer transport-4", bobAns)
	}
	upd := readShareSeatUpdate(t, firstMessage(t, bob))
	if upd.ShareUserID != "bob" || upd.ShareResolved {
		t.Errorf("bob share start seat_update = %+v, want bob/false", upd)
	}
}

func TestShareSocketDeathClearsSlotAndDeletesBothTransports(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-alice")
	collectUntilPong(t, bob, "drain-bob")

	writeMsg(t, alice, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-3" {
		t.Fatalf("alice share_start got %+v, want share_answer transport-3", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	fake.ResetRequests()
	// 套接字死掉，没有 leave 帧：走同一条离开路径，删两条传输、清槽、通知 bob。
	// The socket dies without a leave frame: the same leave path deletes both
	// transports, clears the slot, and tells bob.
	alice.Close()

	// bob 的 seat_update 与显式 leave 相同：Host 交给他，share 消失。服务端
	// 异步察觉死连接，所以阻塞读到帧为止。
	// bob's seat_update matches an explicit leave: Host passes to him and the
	// share is gone. The server notices the dead connection asynchronously, so
	// the read blocks until the frame arrives.
	var raw json.RawMessage
	readMsg(t, bob, &raw)
	fakeplane.JSONEqual(t, raw, `{"method":"seat_update","host_user_id":"bob","share_resolved":false,"seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)
	if msgs := collectUntilPong(t, bob, "sync-bob"); len(msgs) != 0 {
		t.Fatalf("bob got extra frames after the seat_update: %s", msgs)
	}

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (2 deletes + 1 rebind): %+v", len(reqs), reqs)
	}
	assertDeletePair(t, reqs, [][2]string{
		{"transport-1", "token-1"},
		{"transport-3", "token-3"},
	})
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1: %+v", len(binds), binds)
	}
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after socket death = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	// 槽空闲后 bob 能重新开始共享。
	// Once free, bob can start a new share.
	writeMsg(t, bob, shareOfferMsg("tx-bob-share", shareOfferSDP()))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodShareAnswer || bobAns.TransportID != "transport-4" {
		t.Fatalf("bob share_start after alice's socket died got %+v, want share_answer transport-4", bobAns)
	}
}

func TestLastSharerLeaveDeletesBothTransportsAndDestroysRoom(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	collectUntilPong(t, alice, "drain-alice")

	writeMsg(t, alice, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-2" {
		t.Fatalf("alice share_start got %+v, want share_answer transport-2", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))

	fake.ResetRequests()
	leaveAndSync(t, alice)

	// 最后一人同时是共享者：会议与共享两条传输都删，没有可重绑的 Member。
	// The last Member is also the sharer: both meeting and share transports
	// are deleted and there is no remaining Member to rebind.
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 deletes only: %+v", len(reqs), reqs)
	}
	assertDeletePair(t, reqs, [][2]string{
		{"transport-1", "token-1"},
		{"transport-2", "token-2"},
	})
	if _, _, ok := srv.rooms.ShareOwner("room-a"); ok {
		t.Error("Room survived the last sharer's leave")
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("destroyed Room's alice.share still allowed")
	}

	// 房间销毁后的新入会是全新房间，共享槽也空着，可以开始共享。
	// A join after room destruction starts a fresh Room with an empty share
	// slot that can be claimed.
	bob, bobAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1 (fresh room)", got)
	}
	writeMsg(t, bob, shareOfferMsg("tx-bob-share", shareOfferSDP()))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodShareAnswer || bobAns.TransportID != "transport-4" {
		t.Fatalf("bob share_start in fresh room got %+v, want share_answer transport-4", bobAns)
	}
}
