package sfu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// joinMsgWithToken 是 joinMsg 再带上 Room 口令。
// joinMsgWithToken is joinMsg plus the room password.
func joinMsgWithToken(txn, roomID, userID, token string) map[string]any {
	m := joinMsg(txn, roomID, userID)
	m["token"] = token
	return m
}

// testRoomPassword 是建房 Member 的 token 写到 Room 上的口令。
// testRoomPassword is the password the creating Member's token writes onto the Room.
const testRoomPassword = "opensesame"

// passwordMismatchReason 是 Room 存在后，错 token 与缺 token 共用的唯一线上
// reason。测试把各种拒绝互相比较、也与这个字符串比较，两边就漂移不开。
// passwordMismatchReason is the single wire reason a wrong token and a missing
// token share once a Room exists. Tests compare rejections to each other and
// to this string so the two cannot drift apart.
const passwordMismatchReason = "room password is missing or incorrect"

// TestJoinWithCorrectPasswordIsAccepted：建房 Member 的 token 成为 Room 口
// 令，带同一 token 的后来者放行，带别的 token 的不放。
// TestJoinWithCorrectPasswordIsAccepted: the creating Member's token becomes
// the Room password, and a later Member with the same token is admitted.
// A different token is not.
func TestJoinWithCorrectPasswordIsAccepted(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsgWithToken("tx-a", "room-a", "alice", testRoomPassword))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("creator got %+v, want join_accept", acc)
	}
	if acc.RoomID != "room-a" || acc.UserID != "alice" {
		t.Errorf("join_accept = %+v, want room-a/alice", acc)
	}
	if seat, ok := acc.Layout.OwnSeat(); !ok || seat != 1 {
		t.Errorf("creator OwnSeat() = %d,%v, want 1", seat, ok)
	}

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsgWithToken("tx-b", "room-a", "bob", testRoomPassword))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("later joiner got %+v, want join_accept", bobAcc)
	}
	if seat, ok := bobAcc.Layout.OwnSeat(); !ok || seat != 2 {
		t.Errorf("later joiner OwnSeat() = %d,%v, want 2", seat, ok)
	}

	carol := dialWS(t, ts)
	writeMsg(t, carol, joinMsgWithToken("tx-c", "room-a", "carol", "otherpass"))
	method, code, reason := readJoinResult(t, carol)
	if method != protocol.MethodJoinReject || code != protocol.ErrCodeAuthFailed {
		t.Fatalf("different token got method=%s code=%s reason=%s, want join_reject AUTH_FAILED", method, code, reason)
	}
	if reason != passwordMismatchReason {
		t.Errorf("reason = %q, want %q", reason, passwordMismatchReason)
	}
}

// TestCreateRoomRejectsEmptyOrInvalidPassword：空 token、超出 4–32 的 token、
// 或超出 [A-Za-z0-9] 的 token 都不得创建 Room。之后的合法 token 仍拿第一座。
// TestCreateRoomRejectsEmptyOrInvalidPassword: an empty token, a token outside
// 4–32, or a token outside [A-Za-z0-9] must not create a Room. A later valid
// token still takes the first Seat.
func TestCreateRoomRejectsEmptyOrInvalidPassword(t *testing.T) {
	fake := fakeplane.New(t)
	s, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})

	invalid := []string{
		"",
		"abc",
		"ab-cd",
		"ab_cd",
		"has space",
		strings.Repeat("a", 33),
		"密码ab",
	}
	for i, token := range invalid {
		t.Run(fmt.Sprintf("token-%d", i), func(t *testing.T) {
			conn := dialWS(t, ts)
			user := fmt.Sprintf("bad%d", i)
			writeMsg(t, conn, joinMsgWithToken("tx", "room-a", user, token))
			method, code, reason := readJoinResult(t, conn)
			if method != protocol.MethodJoinReject {
				t.Fatalf("token %q got method %s, want join_reject", token, method)
			}
			if code != protocol.ErrCodeInvalidArgument {
				t.Errorf("token %q code = %q, want %s (%s)", token, code, protocol.ErrCodeInvalidArgument, reason)
			}
			// 同一个坏 token 再入一次 room-a，复核拒绝没有留下成员：房间还不
			// 存在时 Join 答的是建会口令的 INVALID_ARGUMENT；DUPLICATE_USER 只
			// 在 user 已是成员且口令匹配时出现，答出它就说明这次拒绝其实注册
			// 了成员。
			// Join room-a again with the same bad token to re-check the rejection
			// left no Member: while the Room does not exist, Join answers the
			// create-password INVALID_ARGUMENT; DUPLICATE_USER only appears when
			// the user is already a Member with a matching password, so seeing it
			// would mean the rejected create had registered one.
			if _, _, err := s.rooms.Join("room-a", user, token); joinErrorCode(err) == protocol.ErrCodeDuplicateUser {
				t.Errorf("token %q created a Member", token)
			}
		})
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("media plane got %d requests on rejected creates, want 0", n)
	}

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsgWithToken("tx-ok", "room-a", "alice", testRoomPassword))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("got %+v, want join_accept after rejected creates", acc)
	}
	if seat, ok := acc.Layout.OwnSeat(); !ok || seat != 1 {
		t.Errorf("OwnSeat() = %d,%v, want the first Seat 1", seat, ok)
	}
}

// TestPasswordLengthBounds 接受 4 与 32 这两个闭区间端点。
// TestPasswordLengthBounds accepts the inclusive ends of 4 and 32.
func TestPasswordLengthBounds(t *testing.T) {
	ts := newTestServer(t, nil)
	for _, token := range []string{"abcd", strings.Repeat("B", 32), "A1b2"} {
		t.Run(token, func(t *testing.T) {
			conn := dialWS(t, ts)
			roomID := "room-" + token[:4]
			writeMsg(t, conn, joinMsgWithToken("tx", roomID, "alice", token))
			var acc protocol.JoinAccept
			readMsg(t, conn, &acc)
			if acc.Method != protocol.MethodJoinAccept || acc.RoomID != roomID {
				t.Fatalf("token len %d got %+v, want join_accept", len(token), acc)
			}
		})
	}
}

// TestRejectedJoinCarriesOneIndistinguishableFailure：Room 存在之后，错
// token、缺 token、带禁用字符的 token 是同一个 AUTH_FAILED。区分它们等于告
// 诉客户端哪一步检查没过。
// TestRejectedJoinCarriesOneIndistinguishableFailure: once a Room exists, a
// wrong token, a missing token, and a token with a forbidden character are
// the same AUTH_FAILED. Distinguishing them would tell a client which check
// fired.
func TestRejectedJoinCarriesOneIndistinguishableFailure(t *testing.T) {
	type rejection struct {
		Code   string
		Reason string
	}
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})
	joinOneWithToken(t, ts, "room-a", "alice", testRoomPassword)
	// 建房入会可能向媒体面要 ICE 服务器。之后的拒绝不得再添任何请求。
	// The creating join may ask the media plane for ICE servers. Rejections
	// after that must not add requests of their own.
	before := len(fake.Requests())

	rejectWith := func(t *testing.T, token string) rejection {
		t.Helper()
		conn := dialWS(t, ts)
		writeMsg(t, conn, joinMsgWithToken("tx-a", "room-a", "mallory", token))
		method, code, reason := readJoinResult(t, conn)
		if method != protocol.MethodJoinReject {
			t.Fatalf("token %q got method %s, want join_reject", token, method)
		}
		if code != protocol.ErrCodeAuthFailed {
			t.Errorf("code = %q, want %q", code, protocol.ErrCodeAuthFailed)
		}
		return rejection{Code: code, Reason: reason}
	}

	want := rejection{Code: protocol.ErrCodeAuthFailed, Reason: passwordMismatchReason}
	for _, token := range []string{"wrongpass", "", "has-hyphen", "ab_cd"} {
		got := rejectWith(t, token)
		if got != want {
			t.Errorf("token %q rejects as %+v, want %+v", token, got, want)
		}
	}
	if n := len(fake.Requests()); n != before {
		t.Errorf("media plane gained %d requests on rejected joins, want 0", n-before)
	}
}

// TestRejectedJoinLeavesSeatAvailable：拒绝不得消耗任何东西，第一个合法
// token 仍拿 Seat 1。
// TestRejectedJoinLeavesSeatAvailable: a refusal must consume nothing, so the
// first valid token still takes Seat 1.
func TestRejectedJoinLeavesSeatAvailable(t *testing.T) {
	fake := fakeplane.New(t)
	s, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})

	rejected := dialWS(t, ts)
	writeMsg(t, rejected, joinMsgWithToken("tx-bad", "room-a", "alice", ""))
	method, code, _ := readJoinResult(t, rejected)
	if method != protocol.MethodJoinReject || code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("empty create got method=%s code=%s, want join_reject INVALID_ARGUMENT", method, code)
	}
	// 再拿同一个空 token 入一次 room-a：拒绝没留下成员时房间还不存在，Join
	// 答的是建会口令的 INVALID_ARGUMENT；DUPLICATE_USER 只在 user 已是成员
	// 且口令匹配时出现，答出它就说明那次拒绝其实注册了成员。
	// Join room-a again with the same empty token: while the rejection left no
	// Member, the Room does not exist and Join answers the create-password
	// INVALID_ARGUMENT; DUPLICATE_USER only appears when the user is already a
	// Member with a matching password, so seeing it would mean the rejected
	// create had registered one.
	if _, _, err := s.rooms.Join("room-a", "alice", ""); joinErrorCode(err) == protocol.ErrCodeDuplicateUser {
		t.Error("a rejected create registered the Member")
	}

	accepted := dialWS(t, ts)
	writeMsg(t, accepted, joinMsgWithToken("tx-ok", "room-a", "alice", testRoomPassword))
	var acc protocol.JoinAccept
	readMsg(t, accepted, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("got %+v, want join_accept after a prior rejection", acc)
	}
	if seat, ok := acc.Layout.OwnSeat(); !ok || seat != 1 {
		t.Errorf("OwnSeat() = %d,%v, want the first Seat 1", seat, ok)
	}
}

// TestTakeoverRequiresPassword：光有一个活跃的 user_id 不足以收回座位。
// TestTakeoverRequiresPassword: a live user_id is not enough to reclaim a Seat.
func TestTakeoverRequiresPassword(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})

	alice := joinOneWithToken(t, ts, "room-a", "alice", testRoomPassword)

	attacker := dialWS(t, ts)
	writeMsg(t, attacker, joinMsgWithToken("tx-attack", "room-a", "alice", "wrongpass"))
	method, code, reason := readJoinResult(t, attacker)
	if method != protocol.MethodJoinReject || code != protocol.ErrCodeAuthFailed {
		t.Fatalf("takeover got method=%s code=%s reason=%s, want AUTH_FAILED", method, code, reason)
	}
	if reason != passwordMismatchReason {
		t.Errorf("reason = %q, want %q", reason, passwordMismatchReason)
	}
	if seat, ok := alice.Layout.OwnSeat(); !ok || seat != 1 {
		t.Errorf("alice's Seat = %d,%v, want unchanged Seat 1", seat, ok)
	}
}

// TestConcurrentCreateSerializesOnTheWinnerPassword：同一新 room_id 的两次
// 建房带不同 token，不可能都赢。输家按赢家的口令被检查。
// TestConcurrentCreateSerializesOnTheWinnerPassword: two creates of one new
// room_id with different tokens cannot both win. The loser is checked against
// the winner's password.
func TestConcurrentCreateSerializesOnTheWinnerPassword(t *testing.T) {
	ts := newTestServer(t, nil)
	passwords := [2]string{"aaaa", "bbbb"}
	for round := 0; round < 8; round++ {
		roomID := fmt.Sprintf("race%d", round)
		start := make(chan struct{})
		var wg sync.WaitGroup
		type outcome struct {
			i            int
			method, code string
			err          error
		}
		results := make(chan outcome, 2)
		conns := [2]*websocket.Conn{dialWS(t, ts), dialWS(t, ts)}
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				msg := joinMsgWithToken("tx", roomID, fmt.Sprintf("user%d", i), passwords[i])
				if err := writeJSON(conns[i], msg); err != nil {
					results <- outcome{i: i, err: err}
					return
				}
				method, code, _, err := readJoinResultErr(conns[i])
				results <- outcome{i: i, method: method, code: code, err: err}
			}(i)
		}
		close(start)
		wg.Wait()
		close(results)

		var winner, loser int
		wins := 0
		for res := range results {
			if res.err != nil {
				t.Fatalf("round %d user%d: %v", round, res.i, res.err)
			}
			switch res.method {
			case protocol.MethodJoinAccept:
				wins++
				winner = res.i
			case protocol.MethodJoinReject:
				loser = res.i
				if res.code != protocol.ErrCodeAuthFailed {
					t.Fatalf("round %d loser code = %s, want AUTH_FAILED", round, res.code)
				}
			default:
				t.Fatalf("round %d user%d method = %s", round, res.i, res.method)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d join_accept, want exactly one", round, wins)
		}

		okConn := dialWS(t, ts)
		writeMsg(t, okConn, joinMsgWithToken("tx-ok", roomID, "carol", passwords[winner]))
		var acc protocol.JoinAccept
		readMsg(t, okConn, &acc)
		if acc.Method != protocol.MethodJoinAccept {
			t.Fatalf("round %d: winner password got %+v, want join_accept", round, acc)
		}
		if seat, ok := acc.Layout.OwnSeat(); !ok || seat != 2 {
			t.Errorf("round %d: OwnSeat() = %d,%v, want 2", round, seat, ok)
		}

		badConn := dialWS(t, ts)
		writeMsg(t, badConn, joinMsgWithToken("tx-bad", roomID, "dave", passwords[loser]))
		method, code, reason := readJoinResult(t, badConn)
		if method != protocol.MethodJoinReject || code != protocol.ErrCodeAuthFailed || reason != passwordMismatchReason {
			t.Fatalf("round %d: loser password got method=%s code=%s reason=%s, want AUTH_FAILED", round, method, code, reason)
		}
	}
}

// joinErrorCode 读出 Join 拒绝携带的线上错误码；err 为空或不是 JoinError 时
// 返回空串，调用方据此把「入会成功」和「别的码」都当成非 DUPLICATE_USER。
// joinErrorCode reads the wire code a Join refusal carries; a nil error or a
// non-JoinError yields the empty string, so callers read both "the join
// succeeded" and "another code" as not-DUPLICATE_USER.
func joinErrorCode(err error) string {
	if je, ok := err.(*room.JoinError); ok {
		return je.Code
	}
	return ""
}

// joinOneWithToken 让一个带 token 的 Member 入会，返回他的 join_accept。
// joinOneWithToken joins one Member carrying a token and returns their
// join_accept.
func joinOneWithToken(t *testing.T, ts *httptest.Server, roomID, userID, token string) protocol.JoinAccept {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsgWithToken("txn-"+userID, roomID, userID, token))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Layout.Mids == nil {
		t.Fatalf("%s got %+v, want join_accept with a Layout", userID, acc)
	}
	return acc
}

func readJoinResult(t *testing.T, conn *websocket.Conn) (method, code, reason string) {
	t.Helper()
	method, code, reason, err := readJoinResultErr(conn)
	if err != nil {
		t.Fatalf("read join result: %v", err)
	}
	return method, code, reason
}

func readJoinResultErr(conn *websocket.Conn) (method, code, reason string, err error) {
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var raw json.RawMessage
	if err = conn.ReadJSON(&raw); err != nil {
		return "", "", "", err
	}
	var env struct {
		Method string `json:"method"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if err = json.Unmarshal(raw, &env); err != nil {
		return "", "", "", err
	}
	return env.Method, env.Code, env.Reason, nil
}

func writeJSON(conn *websocket.Conn, v any) error {
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return conn.WriteJSON(v)
}
