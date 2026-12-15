package sfu

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// 入会闸门。两条连接同时以同一 user_id 入会时，房间里的那个座位最终只能坐一个
// 人；后一条连接不许在「前一条已入会、还没登记」的间隙里拿到 Member 的凭据，
// 否则两条连接双双自居已入会，其中一条成为幽灵传输。
//
// The admission gate. When two connections join with the same user_id at once,
// the Seat can only end up holding one of them; the later one must not take the
// Member's credentials in the gap between "the earlier one is joined" and "it is
// registered", or both consider themselves joined and one becomes a ghost.

// TestJoinGateSerializesOneUserAndReleasesCleanly：同一对 room_id + user_id 的
// 两个持有者不许重叠，不同的 user 互不阻塞，全部放掉之后表里不留东西。
// TestJoinGateSerializesOneUserAndReleasesCleanly: two holders of the same
// room_id + user_id never overlap, different users do not block each other, and
// the table is empty once everyone releases.
func TestJoinGateSerializesOneUserAndReleasesCleanly(t *testing.T) {
	srv, _ := newTestServerWith(t, nil)

	var inside, maxInside int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release := srv.acquireJoinGate("room-a", "bob")
			mu.Lock()
			inside++
			if inside > maxInside {
				maxInside = inside
			}
			mu.Unlock()

			time.Sleep(time.Millisecond)

			mu.Lock()
			inside--
			mu.Unlock()
			release()
		}()
	}
	wg.Wait()
	if maxInside != 1 {
		t.Fatalf("same user held the gate %d at once, want 1", maxInside)
	}

	// 不同的 user 不共用闸门：第一个不放，第二个照样拿得到。
	// Different users do not share a gate: the second is acquired while the
	// first is still held.
	first := srv.acquireJoinGate("room-a", "bob")
	acquired := make(chan struct{})
	go func() {
		second := srv.acquireJoinGate("room-a", "carol")
		second()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("a different user's gate blocked behind bob's")
	}
	first()

	// 引用归零即删：长跑不增长。
	// Reference zero removes the entry, so the table does not grow.
	srv.gatesMu.Lock()
	left := len(srv.gates)
	srv.gatesMu.Unlock()
	if left != 0 {
		t.Fatalf("gate table kept %d entries after every release, want 0", left)
	}
}

// TestHandleJoinHoldsTheGateForTheWholeTransaction：入会事务真的整段被闸门挡
// 住。测试先拿到这对 room+user 的闸门，再让连接入会：闸门放掉之前不许回
// join_accept，放掉之后必须回。没有闸门时这条断言立刻失败，所以它同时是判据
// 与回归门禁。
//
// TestHandleJoinHoldsTheGateForTheWholeTransaction: the admission transaction
// really sits behind the gate end to end. The test takes the gate for the
// room+user pair first, then has a connection join: no join_accept may arrive
// until the gate is released, and one must arrive afterwards. Without the gate
// this assertion fails outright, so it doubles as the discriminator and the
// regression gate.
func TestHandleJoinHoldsTheGateForTheWholeTransaction(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	release := srv.acquireJoinGate("room-a", "bob")
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("tx", "room-a", "bob"))

	// 闸门还被测试拿着：入会事务必须停在里面。
	// The test still holds the gate: the transaction must be stuck inside.
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var early protocol.JoinAccept
	if err := conn.ReadJSON(&early); err == nil {
		t.Fatalf("join answered %+v while the admission gate was held", early)
	}

	release()
	members := waitForSoleMember(t, srv, "room-a", "bob")
	if len(members) != 1 || members[0].Seat != 1 {
		t.Fatalf("after releasing the gate the Room holds %+v, want bob alone in Seat 1", members)
	}
}

// TestHandleJoinGateCoversTakeover：接管路径同样整段在闸门里。旧连接还活着
// 时，第二条连接带同一 user_id 进来，闸门放掉之前不许回 join_accept。
// TestHandleJoinGateCoversTakeover: the takeover path is equally behind the
// gate. With the old connection still open, a second connection with the same
// user_id must not be answered until the gate is released.
func TestHandleJoinGateCoversTakeover(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	old, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	_ = old

	release := srv.acquireJoinGate("room-a", "bob")
	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx-again", "room-a", "bob"))

	again.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var early protocol.JoinAccept
	if err := again.ReadJSON(&early); err == nil {
		t.Fatalf("takeover answered %+v while the admission gate was held", early)
	}

	release()
	readJoinOutcome(t, again, 0)

	members := waitForSoleMember(t, srv, "room-a", "bob")
	if got := seatOf(members, "bob"); got != 1 {
		t.Fatalf("bob seat = %d after the takeover, want 1", got)
	}
}

// TestConcurrentJoinsWithSameUserLeaveOneMember：两条连接同时以同一 user_id
// 入会，两帧 join_accept 都可接受，但座位里最终恰好一个成员、座位号不变，后
// 一个用户落到下一个空位。-race 在整段上必须安静。
//
// TestConcurrentJoinsWithSameUserLeaveOneMember: two connections join with the
// same user_id at once. Both join_accept frames are acceptable, but the Seat
// ends up holding exactly one Member, at the same Seat number, and a later user
// takes the next free Seat. -race must stay silent throughout.
func TestConcurrentJoinsWithSameUserLeaveOneMember(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	for round := 0; round < 15; round++ {
		roomID := fmt.Sprintf("race-join-%d", round)
		joinAndNegotiate(t, ts, roomID, "alice")

		first := dialWS(t, ts)
		second := dialWS(t, ts)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			writeJSON(first, joinMsg("tx-first", roomID, "bob"))
		}()
		go func() {
			defer wg.Done()
			<-start
			writeJSON(second, joinMsg("tx-second", roomID, "bob"))
		}()
		close(start)
		wg.Wait()

		// 两帧都必须被接纳：一帧是全新入会，另一帧是接管。join_reject 说明
		// 前一条连接的入会事务被打断，而它正是双活窗口的另一面。
		// Both frames must be admitted: one is a fresh entry and the other a
		// takeover. A join_reject means the earlier transaction was cut in
		// half, which is the other face of the same double-admission window.
		readJoinOutcome(t, first, round)
		readJoinOutcome(t, second, round)

		// 竞态收场后只能剩一条活着的连接：同 user 只允许一个成员，另一条要么
		// 被接管方关掉，要么自己收尾。两条都能应答 ping 就是双活窗口。
		// Only one connection may survive the race: one user is one Member, so
		// the other is either closed by the taker or finishes on its own. Two
		// connections still answering pings is the double-admission window.
		survivors := 0
		if alive(first) {
			survivors++
		}
		if alive(second) {
			survivors++
		}
		if survivors != 1 {
			t.Fatalf("round %d: %d connections still live after the race, want exactly 1", round, survivors)
		}

		// 座位里恰好一个 bob，且仍在座位 2。
		// Exactly one bob, still in Seat 2.
		members := waitForSoleMember(t, srv, roomID, "bob")
		if got := seatOf(members, "bob"); got != 2 {
			t.Fatalf("round %d: bob seat = %d, want 2", round, got)
		}

		// 后一个用户落在座位 3，证明座位是单一的。
		// A later user lands in Seat 3, proving the Seat is single.
		_, carolAcc := joinAndNegotiate(t, ts, roomID, "carol")
		if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 3 {
			t.Fatalf("round %d: carol seat = %d, want 3 (one bob only)", round, got)
		}
		first.Close()
		second.Close()
	}
}

// readJoinOutcome 读到 join_accept、或连接被接管方关掉为止，跳过席位表广播。
// join_reject 立即失败——那是入会事务被打断的签名。连接被关是接管的正规结局：
// 后到者收回了座位，先到的那条连接就该消失。
//
// readJoinOutcome reads until join_accept or until the connection is closed by
// the taker, skipping seat_update broadcasts. A join_reject fails on sight —
// that is the signature of an admission transaction cut in half. A closed
// connection is a legitimate takeover ending: the later arrival reclaimed the
// Seat, so the earlier connection is meant to disappear.
func readJoinOutcome(t *testing.T, conn *websocket.Conn, round int) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var frame struct {
			Method string `json:"method"`
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if err := conn.ReadJSON(&frame); err != nil {
			return
		}
		switch frame.Method {
		case protocol.MethodJoinAccept:
			return
		case protocol.MethodSeatUpdate:
			continue
		default:
			t.Fatalf("round %d: concurrent join got %s (%s), want join_accept",
				round, frame.Method, frame.Reason)
		}
	}
}

// waitForSoleMember 等房间快照里该 user 只剩一条成员项，返回成员列表。
// waitForSoleMember waits until the Room snapshot holds a single member entry
// for the user, and returns the member list.
func waitForSoleMember(t *testing.T, srv *server, roomID, userID string) []room.MemberState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if snap := srv.rooms.RoomState(roomID); snap != nil {
			n := 0
			for _, m := range snap.Members {
				if m.UserID == userID {
					n++
				}
			}
			if n == 1 {
				return snap.Members
			}
			if n > 1 {
				t.Fatalf("room %s holds %d Members for %s, want exactly 1", roomID, n, userID)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("room %s never settled on one %s", roomID, userID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// alive 报告这条连接是否还能应答一次 ping。
// alive reports whether the connection still answers one ping.
func alive(conn *websocket.Conn) bool {
	if err := writeJSON(conn, map[string]any{"method": protocol.MethodPing, "transaction_id": "p"}); err != nil {
		return false
	}
	var pong protocol.Pong
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if err := conn.ReadJSON(&pong); err != nil {
		return false
	}
	return pong.Method == protocol.MethodPong
}

// seatOf 在成员列表里找某人的座位号，找不到返回 0。
// seatOf finds a user's Seat number in the member list, or 0 when absent.
func seatOf(members []room.MemberState, userID string) int {
	for _, m := range members {
		if m.UserID == userID {
			return m.Seat
		}
	}
	return 0
}
