package sfu

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// hostRoomToken 是每个 Host 测试发送的入会 token。未设部署口令时它就是口
// 令；存下建房者 token 的 Room 也接受后来 Member 用同一个值。
// hostRoomToken is the join token every Host test sends. An unset deployment
// password accepts it; a Room that stores the creator's token accepts the
// same value from later Members.
const hostRoomToken = "meet1234"

// methodTransferHost 是 Host 移交的线上方法名。
// methodTransferHost is the wire name of the Host hand-off.
const methodTransferHost = "transfer_host"

// codeNotHost 拒绝非 Host 的 Member 发起的移交。
// codeNotHost rejects a transfer from a Member who is not Host.
const codeNotHost = "NOT_HOST"

// joinHostMember 以 hostRoomToken 放一名 Member 入会，返回连接、join_accept
// 与 answer 之后的 seat_update。
// joinHostMember admits one Member with hostRoomToken and returns the
// connection, the join_accept, and the post-answer seat_update.
func joinHostMember(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, protocol.JoinAccept, json.RawMessage) {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsgWithToken("", roomID, userID, hostRoomToken))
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

func newHostServer(t *testing.T, maxPeers int) (*fakeplane.Plane, *httptest.Server) {
	t.Helper()
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = maxPeers
		c.ZLMURL = fake.URL()
	})
	return fake, ts
}

// requireHost 断言 raw 是一条 host_user_id 等于 want 的 seat_update。字段缺
// 失本身就是失败：空 Host 与从未点名 Host 的快照不是一回事。
// requireHost fails unless raw is a seat_update whose host_user_id is want.
// A missing field fails on its own: an empty Host is not the same as a
// snapshot that never names one.
func requireHost(t *testing.T, raw json.RawMessage, want string) {
	t.Helper()
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("frame %s is not JSON: %v", raw, err)
	}
	if string(msg["method"]) != `"seat_update"` {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
	host, ok := msg["host_user_id"]
	if !ok {
		t.Fatalf("seat_update %s has no host_user_id", raw)
	}
	var got string
	if err := json.Unmarshal(host, &got); err != nil {
		t.Fatalf("host_user_id %s: %v", host, err)
	}
	if got != want {
		t.Fatalf("host_user_id = %q, want %q (frame %s)", got, want, raw)
	}
}

func nextFrame(t *testing.T, conn *websocket.Conn) json.RawMessage {
	t.Helper()
	var raw json.RawMessage
	readMsg(t, conn, &raw)
	return raw
}

func lastFrame(t *testing.T, conn *websocket.Conn, txn string) json.RawMessage {
	t.Helper()
	msgs := collectUntilPong(t, conn, txn)
	if len(msgs) == 0 {
		t.Fatalf("%s: no frame before the pong", txn)
	}
	return msgs[len(msgs)-1]
}

// readTransferError 发一次移交并读回同步错误。
// readTransferError sends one transfer and reads the synchronous error.
func readTransferError(t *testing.T, conn *websocket.Conn, txn, target string) protocol.ErrorMessage {
	t.Helper()
	writeMsg(t, conn, map[string]any{
		"method":         methodTransferHost,
		"transaction_id": txn,
		"user_id":        target,
	})
	var em protocol.ErrorMessage
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError {
		t.Fatalf("transfer %s got %+v, want error", txn, em)
	}
	if em.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
	}
	return em
}

func TestFirstMemberIsHostAndSnapshotCarriesHostUserID(t *testing.T) {
	_, ts := newHostServer(t, 3)
	alice, _, aliceTable := joinHostMember(t, ts, "room-a", "alice")
	requireHost(t, aliceTable, "alice")

	_, _, bobTable := joinHostMember(t, ts, "room-a", "bob")
	requireHost(t, bobTable, "alice")

	// 已在房间的 Member 在到达快照里听到的是同一位 Host，不只是入会者自己的
	// 那张表。
	// The Member already in the Room hears the same host on the arrival
	// snapshot, not only the joiner's own table.
	requireHost(t, lastFrame(t, alice, "alice-sees-bob"), "alice")
}

func TestHostLeaveFollowsJoinOrderNotSeatOrder(t *testing.T) {
	_, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, carolAcc, _ := joinHostMember(t, ts, "room-a", "carol")
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 3 {
		t.Fatalf("carol seat = %d, want 3", got)
	}

	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-"+name)
	}

	// bob 不是 Host。他离开释放 Seat 2，但不得移动 Host。
	// Bob is not Host. His departure frees Seat 2 and must not move Host.
	leaveAndSync(t, bob)
	requireHost(t, lastFrame(t, alice, "alice-after-bob"), "alice")
	requireHost(t, lastFrame(t, carol, "carol-after-bob"), "alice")

	// dave 复用 Seat 2，排序在 carol 前面，但他入会最晚。
	// Dave reuses Seat 2, which sorts ahead of carol, but he joined last.
	dave, daveAcc, daveTable := joinHostMember(t, ts, "room-a", "dave")
	if got := testkit.SeatFromLayout(t, daveAcc.Layout); got != 2 {
		t.Fatalf("dave seat = %d, want 2 (bob's freed Seat)", got)
	}
	requireHost(t, daveTable, "alice")

	for name, conn := range map[string]*websocket.Conn{"alice": alice, "carol": carol, "dave": dave} {
		collectUntilPong(t, conn, "pre-leave-"+name)
	}
	leaveAndSync(t, alice)

	// 仍在场的人按入会顺序是 carol、然后 dave。Host 是 carol，尽管 dave 坐的
	// 座位号更小。
	// Still present, in join order: carol, then dave. Host is carol, even
	// though dave holds the lower Seat.
	requireHost(t, lastFrame(t, carol, "carol-after-alice"), "carol")
	requireHost(t, lastFrame(t, dave, "dave-after-alice"), "carol")
}

func TestTakeoverKeepsHostForThatUser(t *testing.T) {
	_, ts := newHostServer(t, 3)
	_, _, _ = joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-takeover-"+name)
	}

	// alice 是 Host 且仍被声明。她的新连接是接管，不是排在 join 顺序末尾的新
	// Member。关掉旧 socket 不得触发 leave，否则 Host 会传给 bob。
	// Alice is Host and still declared. Her new connection is a Takeover,
	// not a new Member at the back of the join order. Closing the old socket
	// must not run leave, or Host would pass to bob.
	again, _, againTable := joinHostMember(t, ts, "room-a", "alice")
	requireHost(t, againTable, "alice")
	requireHost(t, lastFrame(t, bob, "bob-after-alice-takeover"), "alice")
	requireHost(t, lastFrame(t, carol, "carol-after-alice-takeover"), "alice")

	// alice 真正离开。Host 传给 bob，join 顺序里的下一位。bob 随后的接管保住
	// 它；他的旧 socket 若是走了 leave，Host 就会传给 carol。
	// Alice leaves for real. Host passes to bob, the next Member in join
	// order. Bob's Takeover then keeps it; a leave of his old socket would
	// have handed Host to carol.
	collectUntilPong(t, carol, "pre-alice-leave")
	collectUntilPong(t, bob, "pre-alice-leave-bob")
	collectUntilPong(t, again, "pre-alice-leave-again")
	leaveAndSync(t, again)
	requireHost(t, lastFrame(t, carol, "carol-bob-is-host"), "bob")

	_, _, bobAgain := joinHostMember(t, ts, "room-a", "bob")
	requireHost(t, bobAgain, "bob")
	requireHost(t, lastFrame(t, carol, "carol-after-bob-takeover"), "bob")
}

func TestTransferHostOnlyFromHostToMemberInRoom(t *testing.T) {
	fake, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-transfer-"+name)
	}

	outsider := dialWS(t, ts)
	outsiderErr := readTransferError(t, outsider, "tx-out", "alice")
	if outsiderErr.Code != protocol.ErrCodeInvalidArgument || !strings.Contains(outsiderErr.Reason, "not joined") {
		t.Fatalf("unjoined transfer got %+v, want %s saying the connection has not joined",
			outsiderErr, protocol.ErrCodeInvalidArgument)
	}

	bobErr := readTransferError(t, bob, "tx-bob", "carol")
	if bobErr.Code != codeNotHost {
		t.Fatalf("non-Host transfer got %+v, want %s", bobErr, codeNotHost)
	}
	if msgs := collectUntilPong(t, alice, "alice-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected transfer changed alice's view: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected transfer changed carol's view: %s", msgs)
	}

	for _, target := range []string{"mallory", "alice"} {
		em := readTransferError(t, alice, "tx-bad-"+target, target)
		if em.Code != protocol.ErrCodeInvalidArgument {
			t.Fatalf("transfer to %s got %+v, want %s", target, em, protocol.ErrCodeInvalidArgument)
		}
	}
	if msgs := collectUntilPong(t, bob, "bob-still-alice"); len(msgs) != 0 {
		t.Fatalf("a rejected transfer moved Host: %s", msgs)
	}

	fake.ResetRequests()
	writeMsg(t, alice, map[string]any{
		"method":         methodTransferHost,
		"transaction_id": "tx-ok",
		"user_id":        "bob",
	})
	requireHost(t, nextFrame(t, alice), "bob")
	requireHost(t, nextFrame(t, bob), "bob")
	requireHost(t, nextFrame(t, carol), "bob")
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("transfer touched the media plane, want no request: %+v", reqs)
	}

	// 现在 Host 在 bob 手里。alice 的第二次尝试得到的是非 Host 拒绝。
	// Bob holds Host now. Alice's second attempt is the non-Host rejection.
	again := readTransferError(t, alice, "tx-alice-again", "carol")
	if again.Code != codeNotHost {
		t.Fatalf("former Host transfer got %+v, want %s", again, codeNotHost)
	}
	if msgs := collectUntilPong(t, carol, "carol-host-unchanged"); len(msgs) != 0 {
		t.Fatalf("rejected transfer after the hand-off still changed carol's view: %s", msgs)
	}
}

func TestEmptyRoomClearsHost(t *testing.T) {
	_, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "pre-empty-alice")
	collectUntilPong(t, bob, "pre-empty-bob")
	leaveAndSync(t, alice)
	// bob 的队列里还压着 alice 的离开快照。先排掉它再离开，否则 leaveAndSync
	// 会把那帧读进来而不是 pong。
	// Bob still has Alice's leave snapshot queued. Drain it before his own
	// leave, or leaveAndSync reads that frame instead of the pong.
	collectUntilPong(t, bob, "bob-sees-alice-gone")
	leaveAndSync(t, bob)

	// Room 没了。下一个建房者是 Host，不是上一个。
	// The Room is gone. The next creator is Host, not the previous one.
	_, _, carolTable := joinHostMember(t, ts, "room-a", "carol")
	requireHost(t, carolTable, "carol")
}
