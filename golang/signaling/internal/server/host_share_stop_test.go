package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

func writeHostShareStop(t *testing.T, conn *websocket.Conn, txn, target string) {
	t.Helper()
	writeMsg(t, conn, map[string]any{
		"method":         protocol.MethodHostShareStop,
		"transaction_id": txn,
		"user_id":        target,
	})
}

func readHostShareStopError(t *testing.T, conn *websocket.Conn, txn, target string) protocol.ErrorMessage {
	t.Helper()
	writeHostShareStop(t, conn, txn, target)
	var em protocol.ErrorMessage
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError {
		t.Fatalf("host_share_stop %s got %+v, want error", txn, em)
	}
	if em.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
	}
	return em
}

func requireHostShareStopRelay(t *testing.T, raw json.RawMessage, txn, userID string) {
	t.Helper()
	var msg struct {
		Method        string `json:"method"`
		TransactionID string `json:"transaction_id"`
		UserID        string `json:"user_id"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("frame %s is not JSON: %v", raw, err)
	}
	if msg.Method != protocol.MethodHostShareStop {
		t.Fatalf("frame %s method = %q, want %s", raw, msg.Method, protocol.MethodHostShareStop)
	}
	if msg.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", msg.TransactionID, txn)
	}
	if msg.UserID != userID {
		t.Errorf("user_id = %q, want %s", msg.UserID, userID)
	}
}

// startShareFor 让 sharer 通过真实的 share_start 事务开一路共享，把每个连接紧随
// 其后的 seat_update 消费掉，并把共享者断言为 sharer。
// startShareFor drives one real share_start transaction for the sharer and consumes
// the seat_update each connection receives right after it, asserting the sharer.
func startShareFor(t *testing.T, conns map[string]*websocket.Conn, sharer, txn string) {
	t.Helper()
	writeMsg(t, conns[sharer], shareOfferMsg(txn, shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, conns[sharer], &ans)
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("share_start for %s got %+v, want share_answer", sharer, ans)
	}
	for name, conn := range conns {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != sharer {
			t.Errorf("%s seat_update after %s share_start = %+v, want share_user_id %s", name, sharer, upd, sharer)
		}
	}
}

func TestHostShareStopRelaysOnlyToTargetAndLeavesStateUntilTargetStopsShare(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")
	conns := map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol}
	for name, conn := range conns {
		collectUntilPong(t, conn, "pre-"+name)
	}
	startShareFor(t, conns, "bob", "tx-share")

	fake.ResetRequests()
	writeHostShareStop(t, alice, "tx-stop", "bob")
	requireHostShareStopRelay(t, nextFrame(t, bob), "tx-stop", "bob")
	if msgs := collectUntilPong(t, bob, "bob-only-relay"); len(msgs) != 0 {
		t.Fatalf("host_share_stop sent more frames than the one relay to bob: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-no-reply"); len(msgs) != 0 {
		t.Fatalf("host_share_stop success replied to the Host: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-untouched"); len(msgs) != 0 {
		t.Fatalf("host_share_stop reached carol: %s", msgs)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("host_share_stop touched the media plane, want no request: %+v", reqs)
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "bob" || resolved {
		t.Fatalf("share owner after relay = %q/%v/%v, want bob/false/true (relay must not change state)",
			user, resolved, ok)
	}
	if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.ShareUserID != "bob" {
		t.Fatalf("room snapshot after relay = %+v, want share_user_id bob", snap)
	}

	// 目标自己发 share_stop 之后才清槽、重绑并广播。
	// Only after the target sends share_stop is the slot cleared, rebound, and broadcast.
	writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-target-stop"})
	for name, conn := range conns {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "" || upd.ShareResolved {
			t.Errorf("%s stop seat_update share = %q/%v, want empty/false", name, upd.ShareUserID, upd.ShareResolved)
		}
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "" {
		t.Fatalf("share slot still owned by %q after target share_stop", user)
	}
	reqs := fake.Requests()
	if len(reqs) != 4 {
		t.Fatalf("target share_stop made %d media requests, want 4 (delete + 3 rebinds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	for i := 1; i < 4; i++ {
		fakeplane.AssertRequest(t, reqs[i], "POST", "/index/api/webRoomBinding")
	}
}

func TestHostShareStopRejectsUnjoinedNonHostAndNonSharing(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")
	conns := map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol}
	for name, conn := range conns {
		collectUntilPong(t, conn, "pre-"+name)
	}

	outsider := dialWS(t, ts)
	em := readHostShareStopError(t, outsider, "tx-out", "bob")
	if em.Code != protocol.ErrCodeInvalidArgument || !strings.Contains(em.Reason, "not joined") {
		t.Fatalf("unjoined host_share_stop got %+v, want %s saying the connection has not joined",
			em, protocol.ErrCodeInvalidArgument)
	}

	// 没人共享时，Host 指向任何目标（成员、自己、空）都是 NOT_SHARING。
	// With no share, the Host targeting anyone (member, self, empty) answers NOT_SHARING.
	for _, spec := range []struct{ txn, target string }{
		{"tx-none-bob", "bob"},
		{"tx-none-self", "alice"},
		{"tx-none-empty", ""},
	} {
		em = readHostShareStopError(t, alice, spec.txn, spec.target)
		if em.Code != protocol.ErrCodeNotSharing {
			t.Fatalf("host_share_stop %s with no share got %+v, want %s",
				spec.txn, em, protocol.ErrCodeNotSharing)
		}
	}
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		if msgs := collectUntilPong(t, conn, name+"-none-untouched"); len(msgs) != 0 {
			t.Fatalf("a rejected host_share_stop reached %s: %s", name, msgs)
		}
	}

	startShareFor(t, conns, "bob", "tx-share")
	fake.ResetRequests()

	// 非 Host 发 host_share_stop：先看 Host 身份，不管是当前共享者还是旁观者。
	// A non-Host sending host_share_stop is refused on Host identity first, whether
	// they are the current sharer or a bystander.
	for name, spec := range map[string]struct{ txn, target string }{
		"bob":   {"tx-bob-not-host", "carol"},
		"carol": {"tx-carol-not-host", "bob"},
	} {
		conn := conns[name]
		em = readHostShareStopError(t, conn, spec.txn, spec.target)
		if em.Code != protocol.ErrCodeNotHost {
			t.Fatalf("non-Host %s host_share_stop got %+v, want %s", name, em, protocol.ErrCodeNotHost)
		}
		if !strings.Contains(em.Reason, "share") {
			t.Errorf("non-Host host_share_stop reason = %q, want it to mention share", em.Reason)
		}
	}
	for name, conn := range conns {
		if msgs := collectUntilPong(t, conn, name+"-non-host-untouched"); len(msgs) != 0 {
			t.Fatalf("a rejected non-Host host_share_stop delivered frames to %s: %s", name, msgs)
		}
	}

	// Host 指向当前没在共享的成员、不在房间的名字和空值：NOT_SHARING，且
	// 当前共享者收不到中继。
	// The Host targeting a member who is not sharing, an unknown name, or an
	// empty value answers NOT_SHARING, and the current sharer receives no relay.
	for _, spec := range []struct{ txn, target string }{
		{"tx-carol-not-sharing", "carol"},
		{"tx-mallory-not-sharing", "mallory"},
		{"tx-empty-not-sharing", ""},
	} {
		em = readHostShareStopError(t, alice, spec.txn, spec.target)
		if em.Code != protocol.ErrCodeNotSharing {
			t.Fatalf("host_share_stop to %q got %+v, want %s", spec.target, em, protocol.ErrCodeNotSharing)
		}
	}
	for name, conn := range conns {
		if msgs := collectUntilPong(t, conn, name+"-not-sharing-untouched"); len(msgs) != 0 {
			t.Fatalf("a rejected host_share_stop delivered frames to %s: %s", name, msgs)
		}
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "bob" {
		t.Fatalf("share slot owner = %q after rejected host_share_stop, want bob", user)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("rejected host_share_stop touched the media plane, want no request: %+v", reqs)
	}

	// Room 记着 bob 是共享者，但他的连接不在登记表里：明确失败，不假装成功。
	// The Room records bob as the sharer but his connection is not in the registry:
	// an explicit failure, never a silent success.
	srv.sessionsMu.Lock()
	delete(srv.sessions, sessionKey("room-a", "bob"))
	srv.sessionsMu.Unlock()
	em = readHostShareStopError(t, alice, "tx-not-connected", "bob")
	if em.Code != protocol.ErrCodeInvalidArgument || !strings.Contains(em.Reason, "not connected") {
		t.Fatalf("host_share_stop with target session missing got %+v, want %s saying not connected",
			em, protocol.ErrCodeInvalidArgument)
	}
	if msgs := collectUntilPong(t, alice, "alice-after-not-connected"); len(msgs) != 0 {
		t.Fatalf("host_share_stop with missing target session sent extra frames: %s", msgs)
	}
}

func TestHostShareStopRejectsTargetingSelf(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	conns := map[string]*websocket.Conn{"alice": alice, "bob": bob}
	for name, conn := range conns {
		collectUntilPong(t, conn, "pre-"+name)
	}

	em := readHostShareStopError(t, alice, "tx-self-none", "alice")
	if em.Code != protocol.ErrCodeNotSharing {
		t.Fatalf("Host targeting self while not sharing got %+v, want %s", em, protocol.ErrCodeNotSharing)
	}

	startShareFor(t, conns, "alice", "tx-alice-share")
	fake.ResetRequests()
	// Host 指向自己且自己正在共享：服务端明确拒绝，中继自己的连接会把
	// 「主持人已停止你的共享」误发给自己；自己的共享只走 share_stop。
	// The Host targeting themselves while sharing is explicitly refused; relaying
	// to their own connection would toast "主持人已停止你的共享" at themselves.
	// A Host's own share is stopped only through share_stop.
	em = readHostShareStopError(t, alice, "tx-self-share", "alice")
	if em.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("self-target host_share_stop got %+v, want %s", em, protocol.ErrCodeInvalidArgument)
	}
	if !strings.Contains(em.Reason, "share") {
		t.Errorf("self-target host_share_stop reason = %q, want it to mention share", em.Reason)
	}
	if msgs := collectUntilPong(t, alice, "alice-after-self-reject"); len(msgs) != 0 {
		t.Fatalf("self-target host_share_stop sent extra frames to alice: %s", msgs)
	}
	if msgs := collectUntilPong(t, bob, "bob-untouched-self-reject"); len(msgs) != 0 {
		t.Fatalf("self-target host_share_stop reached bob: %s", msgs)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("self-target host_share_stop touched the media plane, want no request: %+v", reqs)
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "alice" {
		t.Fatalf("share owner after self-target rejection = %q, want alice", user)
	}
}

func TestHostMuteAndUnmuteDoNotAffectShare(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")
	conns := map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol}
	for name, conn := range conns {
		collectUntilPong(t, conn, "pre-"+name)
	}
	startShareFor(t, conns, "bob", "tx-share")
	fake.ResetRequests()

	writeHostMute(t, alice, "tx-mute", "bob", true, true)
	requireHostMute(t, nextFrame(t, bob), "tx-mute", "bob", true, true)
	for name, conn := range conns {
		if msgs := collectUntilPong(t, conn, name+"-after-mute"); len(msgs) != 0 {
			t.Fatalf("host_mute sent extra frames to %s: %s", name, msgs)
		}
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("host_mute touched the media plane, want no request: %+v", reqs)
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "bob" {
		t.Fatalf("share owner after host_mute = %q, want bob (mute must not stop the share)", user)
	}

	writeHostUnmute(t, alice, "tx-unmute", "bob", true, true)
	requireHostUnmute(t, nextFrame(t, bob), "tx-unmute", "bob", true, true)
	for name, conn := range conns {
		if msgs := collectUntilPong(t, conn, name+"-after-unmute"); len(msgs) != 0 {
			t.Fatalf("host_unmute sent extra frames to %s: %s", name, msgs)
		}
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("host_unmute touched the media plane, want no request: %+v", reqs)
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "bob" {
		t.Fatalf("share owner after host_unmute = %q, want bob (unmute must keep the share)", user)
	}

	// Share 仍由目标自己的 share_stop 结束。
	// The share is still ended by the target's own share_stop.
	writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-stop"})
	for name, conn := range conns {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "" {
			t.Errorf("%s stop seat_update still carries share %q after host_mute lifecycle", name, upd.ShareUserID)
		}
	}
}
