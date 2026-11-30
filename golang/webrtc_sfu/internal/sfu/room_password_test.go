package sfu

import (
	"net/http/httptest"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// joinMsgWithToken is joinMsg plus the room password.
func joinMsgWithToken(txn, roomID, userID, token string) map[string]any {
	m := joinMsg(txn, roomID, userID)
	m["token"] = token
	return m
}

// testRoomPassword is the password the password tests deploy with.
const testRoomPassword = "opensesame"

// withRoomPassword is the config mutation the password tests start from.
func withRoomPassword(c *config.Config) { c.RoomPassword = testRoomPassword }

// TestJoinWithCorrectPasswordIsAccepted is the happy path: the token matches,
// so the join behaves exactly as it does on an unprotected deployment.
func TestJoinWithCorrectPasswordIsAccepted(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		withRoomPassword(c)
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsgWithToken("tx-a", "room-a", "alice", testRoomPassword))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("got %+v, want join_accept", acc)
	}
	if acc.RoomID != "room-a" || acc.UserID != "alice" {
		t.Errorf("join_accept = %+v, want room-a/alice", acc)
	}
	if len(acc.Layout.Mids) == 0 {
		t.Error("join_accept carries an empty Layout, want the Member's Layout")
	}
}

// TestJoinWithoutConfiguredPasswordAcceptsAnyToken pins the compatibility
// promise: an unset password means the check is off, so a client that sends
// nothing (or junk) still joins. Local runs depend on this.
func TestJoinWithoutConfiguredPasswordAcceptsAnyToken(t *testing.T) {
	for _, token := range []string{"", "anything", "a-much-longer-value-than-the-password"} {
		t.Run("token="+token, func(t *testing.T) {
			ts := newTestServer(t, nil)
			conn := dialWS(t, ts)
			writeMsg(t, conn, joinMsgWithToken("tx-a", "room-a", "alice", token))
			var acc protocol.JoinAccept
			readMsg(t, conn, &acc)
			if acc.Method != protocol.MethodJoinAccept {
				t.Fatalf("got %+v, want join_accept when no password is configured", acc)
			}
		})
	}
}

// TestRejectedJoinCarriesOneIndistinguishableFailure is the anti-probing
// requirement: a wrong token and a missing token must produce byte-identical
// rejections. If a client could tell them apart it would learn whether the
// room is protected at all before guessing.
func TestRejectedJoinCarriesOneIndistinguishableFailure(t *testing.T) {
	type rejection struct {
		Code   string
		Reason string
	}
	rejectWith := func(t *testing.T, token string) rejection {
		t.Helper()
		fake := fakeplane.New(t)
		ts := newTestServer(t, func(c *config.Config) {
			withRoomPassword(c)
			c.ZLMURL = fake.URL()
		})
		conn := dialWS(t, ts)
		writeMsg(t, conn, joinMsgWithToken("tx-a", "room-a", "alice", token))
		var rej protocol.JoinReject
		readMsg(t, conn, &rej)
		if rej.Method != protocol.MethodJoinReject {
			t.Fatalf("got %+v, want join_reject", rej)
		}
		if rej.Code != protocol.ErrCodeAuthFailed {
			t.Errorf("code = %q, want %q", rej.Code, protocol.ErrCodeAuthFailed)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("media plane got %d requests on a rejected join, want 0", n)
		}
		return rejection{Code: rej.Code, Reason: rej.Reason}
	}

	wrong := rejectWith(t, "wrong-password")
	missing := rejectWith(t, "")
	if wrong != missing {
		t.Errorf("wrong token rejects as %+v but missing token rejects as %+v; the two must be indistinguishable",
			wrong, missing)
	}
}

// TestRejectedJoinLeavesSeatAvailable: a refusal must consume nothing. The
// room must still be empty afterwards, so a client with the right password
// takes the first Seat rather than the second.
func TestRejectedJoinLeavesSeatAvailable(t *testing.T) {
	fake := fakeplane.New(t)
	s, ts := newTestServerWith(t, func(c *config.Config) {
		withRoomPassword(c)
		c.ZLMURL = fake.URL()
	})

	rejected := dialWS(t, ts)
	writeMsg(t, rejected, joinMsgWithToken("tx-bad", "room-a", "alice", "wrong"))
	var rej protocol.JoinReject
	readMsg(t, rejected, &rej)
	if rej.Code != protocol.ErrCodeAuthFailed {
		t.Fatalf("got %+v, want AUTH_FAILED", rej)
	}

	// The refused user_id must not be a Member either, or the failed attempt
	// would have reserved the name and blocked the real join.
	if s.rooms.IsMember("room-a", "alice") {
		t.Error("a rejected join registered the Member, want no Room state touched")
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

// TestTakeoverRequiresPassword is the hole this ticket would otherwise open.
// Takeover re-claims an existing Seat from a user_id alone, so an unauthenticated
// client that knows a live member's user_id could hijack their Seat by sending
// join. The password must be checked before the takeover branch.
func TestTakeoverRequiresPassword(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		withRoomPassword(c)
		c.ZLMURL = fake.URL()
	})

	alice := joinOneWithToken(t, ts, "room-a", "alice", testRoomPassword)

	attacker := dialWS(t, ts)
	writeMsg(t, attacker, joinMsgWithToken("tx-attack", "room-a", "alice", "wrong"))
	var rej protocol.JoinReject
	readMsg(t, attacker, &rej)
	if rej.Code != protocol.ErrCodeAuthFailed {
		t.Fatalf("got %+v, want AUTH_FAILED on a takeover attempt, not a Seat", rej)
	}

	// Alice still owns her Seat: the failed takeover must not have moved her.
	if seat, ok := alice.Layout.OwnSeat(); !ok || seat != 1 {
		t.Errorf("alice's Seat = %d,%v, want unchanged Seat 1", seat, ok)
	}
}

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
