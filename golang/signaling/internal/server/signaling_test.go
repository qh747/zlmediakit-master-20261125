package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

func TestWSJoinTwoClientsGetDistinctSeats(t *testing.T) {
	ts := newTestServer(t, func(c *config.Config) { c.MaxPeers = 3 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-alice", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("method = %q, want join_accept", acc.Method)
	}
	if acc.TransactionID != "tx-alice" {
		t.Errorf("transaction_id = %q, want tx-alice", acc.TransactionID)
	}
	if acc.RoomID != "room-a" || acc.UserID != "alice" {
		t.Errorf("room_id/user_id = %q/%q, want room-a/alice", acc.RoomID, acc.UserID)
	}
	if got := len(acc.Layout.Mids); got != 2*3+2 {
		t.Errorf("alice got %d m-lines, want %d", got, 2*3+2)
	}
	aliceSeat := testkit.SeatFromLayout(t, acc.Layout)
	if aliceSeat != 1 {
		t.Errorf("alice seat = %d, want 1 (lowest free)", aliceSeat)
	}
	// alice 在 3 座房间里坐 Seat 1：Uplink 占 mids 0,1，两个远端 Seat 占 2,3
	// 与 4,5，尾部 Share Slot 占 6,7。无论坐哪个座位 mid 都连续，因为浏览器
	// 按顺序分配、写不出洞。
	// alice holds Seat 1 in a 3-Seat Room: Uplink takes mids 0,1, the two
	// remote Seats take 2,3 and 4,5, and the tail Share Slot takes 6,7. mid
	// values are contiguous whatever the Seat, because a browser assigns them
	// sequentially and cannot write holes.
	assertMidSet(t, acc.Layout, []string{"0", "1", "2", "3", "4", "5", "6", "7"})

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	bobSeat := testkit.SeatFromLayout(t, bobAcc.Layout)
	if bobSeat == aliceSeat {
		t.Errorf("bob got the same seat as alice: %d", bobSeat)
	}
	if bobSeat != 2 {
		t.Errorf("bob seat = %d, want 2", bobSeat)
	}
	// bob 坐 Seat 2：mids 仍是 0..7，但 Seat 1 与 Seat 3 那两对携带的
	// seat_id 与 alice 的 Layout 不同。
	// bob holds Seat 2: still mids 0..7, but Seat 1's pair and Seat 3's pair
	// carry different seat_ids than in alice's Layout.
	assertMidSet(t, bobAcc.Layout, []string{"0", "1", "2", "3", "4", "5", "6", "7"})

	// 自己的座位不编进 mid 值里，所以必须只凭 seat_ids 就能找回——与前端用的
	// 是同一个推导。
	// The own Seat is not encoded in the mid values, so it must be recoverable
	// from the seat_ids alone — the same derivation the front end uses.
	if got := testkit.SeatFromLayout(t, acc.Layout); got != 1 {
		t.Errorf("alice's own seat = %d, want 1", got)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 2 {
		t.Errorf("bob's own seat = %d, want 2", got)
	}

	// 每份 Layout 里 Uplink 那对都坐在 mid 0/1。
	// Uplink pair sits at mid 0/1 in every Layout.
	for name, l := range map[string]layout.Layout{"alice": acc.Layout, "bob": bobAcc.Layout} {
		if g := l.Mids[0]; g.Mid != "0" || g.Kind != "uplink" || g.Type != "audio" || g.Direction != "sendonly" {
			t.Errorf("%s uplink mid 0 = %+v", name, g)
		}
		if g := l.Mids[1]; g.Mid != "1" || g.Kind != "uplink" || g.Type != "video" || g.Direction != "sendonly" {
			t.Errorf("%s uplink mid 1 = %+v", name, g)
		}
		// 尾部 Share Slot：先视频后音频，seat_id 留空，都是 recvonly。
		// The tail Share Slot: video then audio, null seat_id, both recvonly.
		if g := l.Mids[len(l.Mids)-2]; g.Mid != "6" || g.Kind != "share" || g.SeatID != nil || g.Type != "video" || g.Direction != "recvonly" {
			t.Errorf("%s share video mid = %+v, want mid 6 video recvonly with null seat_id", name, g)
		}
		if g := l.Mids[len(l.Mids)-1]; g.Mid != "7" || g.Kind != "share" || g.SeatID != nil || g.Type != "audio" || g.Direction != "recvonly" {
			t.Errorf("%s share audio mid = %+v, want mid 7 audio recvonly with null seat_id", name, g)
		}
	}
}

func TestWSJoinAcceptCarriesEmptyIceServers(t *testing.T) {
	ts := newTestServer(t, nil)
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))

	var raw map[string]json.RawMessage
	readMsg(t, conn, &raw)
	rawIce, ok := raw["ice_servers"]
	if !ok {
		t.Fatal("join_accept has no ice_servers field")
	}
	var ice []protocol.ICEServer
	if err := json.Unmarshal(rawIce, &ice); err != nil {
		t.Fatalf("ice_servers %s: %v", rawIce, err)
	}
	if len(ice) != 0 {
		t.Errorf("ice_servers = %v, want empty array at this stage", ice)
	}
	if strings.TrimSpace(string(rawIce)) != "[]" {
		t.Errorf("ice_servers = %s, want [] (present but empty)", rawIce)
	}
}

func TestWSRoomFullLeavesRoomUntouched(t *testing.T) {
	ts := newTestServer(t, func(c *config.Config) { c.MaxPeers = 2 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	if aliceAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("alice got %+v, want join_accept", aliceAcc)
	}

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("bob got %+v, want join_accept", bobAcc)
	}

	carol := dialWS(t, ts)
	writeMsg(t, carol, joinMsg("tx-carol", "room-a", "carol"))
	var rej protocol.JoinReject
	readMsg(t, carol, &rej)
	if rej.Method != protocol.MethodJoinReject || rej.Code != protocol.ErrCodeRoomFull {
		t.Fatalf("got %+v, want join_reject %s", rej, protocol.ErrCodeRoomFull)
	}
	if rej.TransactionID != "tx-carol" {
		t.Errorf("transaction_id = %q, want tx-carol", rej.TransactionID)
	}

	// 被拒的入会不得碰 Room 半根毫毛：carol 再试仍被拒，而一次离开恰好给她
	// 空出一个座位。
	// The rejected join must not have touched the Room: carol is still
	// rejected, and one leave frees exactly one seat for her.
	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var rej2 protocol.JoinReject
	readMsg(t, carol, &rej2)
	if rej2.Code != protocol.ErrCodeRoomFull {
		t.Fatalf("second attempt code = %s, want %s", rej2.Code, protocol.ErrCodeRoomFull)
	}

	leaveAndSync(t, alice)

	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var carolAcc protocol.JoinAccept
	readMsg(t, carol, &carolAcc)
	if carolAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("carol got %+v, want join_accept", carolAcc)
	}
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 1 {
		t.Errorf("carol seat = %d, want 1 (alice's freed seat)", got)
	}
}

func TestWSLeaveFreesSeatForNextJoin(t *testing.T) {
	ts := newTestServer(t, func(c *config.Config) { c.MaxPeers = 2 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)

	leaveAndSync(t, alice)

	carol := dialWS(t, ts)
	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var carolAcc protocol.JoinAccept
	readMsg(t, carol, &carolAcc)
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 1 {
		t.Errorf("carol seat = %d, want 1", got)
	}
}

func TestWSLastLeaveDestroysRoom(t *testing.T) {
	ts := newTestServer(t, nil)

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	if got := testkit.SeatFromLayout(t, acc.Layout); got != 1 {
		t.Fatalf("alice seat = %d, want 1", got)
	}
	leaveAndSync(t, alice)

	// Room 已经没了：之后对同一 room_id 的入会拿到全新 Layout、坐最低号座。
	// The Room is gone: a later join to the same room_id gets a fresh Layout
	// at the lowest Seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.RoomID != "room-a" {
		t.Errorf("room_id = %q, want room-a", bobAcc.RoomID)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1", got)
	}
}

func TestWSGeneratesRoomID(t *testing.T) {
	ts := newTestServer(t, nil)

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	if acc.RoomID == "" {
		t.Fatal("join_accept room_id empty, want a generated id")
	}
	if !room.IDPattern.MatchString(acc.RoomID) {
		t.Errorf("generated room_id %q violates the permitted character set", acc.RoomID)
	}

	// 生成的 id 就是房间的地址：第二个 Member 拿它入会，坐到下一个座位。
	// The generated id addresses the Room: a second Member joining it lands
	// in the next seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", acc.RoomID, "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.RoomID != acc.RoomID {
		t.Errorf("bob room_id = %q, want %q", bobAcc.RoomID, acc.RoomID)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 2 {
		t.Errorf("bob seat = %d, want 2", got)
	}
}

func TestWSRejectsBadCharset(t *testing.T) {
	ts := newTestServer(t, nil)
	cases := []struct {
		name   string
		roomID string
		userID string
	}{
		{name: "room_id with slash", roomID: "a/b", userID: "alice"},
		{name: "room_id with space", roomID: "a b", userID: "alice"},
		{name: "room_id non-ascii", roomID: "会议室", userID: "alice"},
		{name: "user_id empty", roomID: "room-a", userID: ""},
		{name: "user_id with slash", roomID: "room-a", userID: "a/b"},
		{name: "user_id with space", roomID: "room-a", userID: "a b"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			conn := dialWS(t, ts)
			writeMsg(t, conn, joinMsg("", c.roomID, c.userID))
			var rej protocol.JoinReject
			readMsg(t, conn, &rej)
			if rej.Method != protocol.MethodJoinReject || rej.Code != protocol.ErrCodeInvalidArgument {
				t.Fatalf("got %+v, want join_reject %s", rej, protocol.ErrCodeInvalidArgument)
			}

			// 被拒的入会不得把连接弄坏：随后一次合法入会照样成功。
			// A rejected join must not poison the connection: a valid join
			// afterwards succeeds.
			writeMsg(t, conn, joinMsg("", fmt.Sprintf("room-ok-%d", i), "alice"))
			var acc protocol.JoinAccept
			readMsg(t, conn, &acc)
			if acc.Method != protocol.MethodJoinAccept {
				t.Fatalf("got %+v, want join_accept", acc)
			}
		})
	}
}

func TestWSEnvelopeErrors(t *testing.T) {
	ts := newTestServer(t, nil)
	conn := dialWS(t, ts)

	// 坏帧收到的是一条非致命的 error 消息。
	// A malformed frame is answered with a non-fatal error message.
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{not json")); err != nil {
		t.Fatalf("write: %v", err)
	}
	var em protocol.ErrorMessage
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("got %+v, want error %s", em, protocol.ErrCodeInvalidArgument)
	}

	// 未知方法同样如此应答。`offer` 已实现，这里的未知方法取任意别的名字。
	// An unknown method is answered the same way. `offer` is implemented, so
	// the unknown method here is anything else.
	writeMsg(t, conn, map[string]any{"method": "bogus", "transaction_id": "tx1", "sdp": "v=0"})
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("got %+v, want error %s", em, protocol.ErrCodeInvalidArgument)
	}
	if em.TransactionID != "tx1" {
		t.Errorf("transaction_id = %q, want tx1", em.TransactionID)
	}

	// 两次错误之后连接都还活着。
	// The connection survives both errors.
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("got %+v, want join_accept", acc)
	}
}

func assertMidSet(t *testing.T, l layout.Layout, want []string) {
	t.Helper()
	got := testkit.MidSet(l)
	if len(got) != len(want) {
		t.Errorf("layout has %d mids %v, want %d %v", len(got), l.Mids, len(want), want)
		return
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("mid %s missing from layout %v", w, l.Mids)
		}
	}
}

// TestWSRejectsSecondJoinOnOneConnection：一条连接至多持有一个成员身份；第二
// 次 join 被拒绝，而不是悄悄把会话改绑到另一个 Room。
// TestWSRejectsSecondJoinOnOneConnection: a connection holds at most one
// membership; a second join is refused rather than silently rebinding the
// session to another Room.
func TestWSRejectsSecondJoinOnOneConnection(t *testing.T) {
	ts := newTestServer(t, nil)
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

	writeMsg(t, conn, joinMsg("tx-again", "room-b", "bob"))
	var rej protocol.JoinReject
	readMsg(t, conn, &rej)
	if rej.Method != protocol.MethodJoinReject || rej.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("got %+v, want join_reject %s", rej, protocol.ErrCodeInvalidArgument)
	}
}
