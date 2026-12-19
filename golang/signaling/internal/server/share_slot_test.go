package server

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// 一房一路的 Slot 契约：先占槽再协商，槽忙时任何后来的开始都不触达媒体面；
// 失败与交错的窄回滚不删别人的传输、不覆盖新的共享行，绑定顺序不把新共享
// 盖回旧的。
// The one-share-per-Room slot contract: claim the slot before negotiating, so
// a later start while busy never reaches the media plane; narrow rollbacks and
// interleavings delete neither another share's transport nor overwrite its
// rows, and bind ordering never paints a stale share over a new one.

func waitForMedia(t *testing.T, fake *fakeplane.Plane, method, path string, atLeast int) []fakeplane.Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		reqs := fakeplane.Filter(fake.Requests(), method, path)
		if len(reqs) >= atLeast {
			return reqs
		}
		if time.Now().After(deadline) {
			t.Fatalf("media plane saw %d %s %s requests, want at least %d: %+v",
				len(reqs), method, path, atLeast, fake.Requests())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type shareRow struct {
	SeatID string  `json:"seat_id"`
	RTPID  *string `json:"rtp_id"`
	Stream *string `json:"stream"`
}

func shareRowOf(t *testing.T, body string) shareRow {
	t.Helper()
	var in struct {
		Seats []json.RawMessage `json:"seats"`
	}
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatalf("bind body %q: %v", body, err)
	}
	if len(in.Seats) == 0 {
		t.Fatalf("bind body %q has no seats", body)
	}
	var row shareRow
	if err := json.Unmarshal(in.Seats[len(in.Seats)-1], &row); err != nil {
		t.Fatalf("last seat %s: %v", in.Seats[len(in.Seats)-1], err)
	}
	return row
}

func TestShareStartClaimsSlotBeforeNegotiateAndBlocksLaterStarts(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	fake.HookBaseURL = ts.URL

	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	fake.ResetRequests()
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer release()
	fake.SetHoldNextNegotiateStream("alice.share", hold)

	writeMsg(t, alice, shareOfferMsg("tx-inflight", shareOfferSDP()))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)

	// 协商还没回来，槽已经占住：hook 放行当前共享者的 .share，后到请求在槽上
	// 就被拒绝，完全不会触达媒体面。
	// Before negotiation returns the slot is already claimed: the hook allows
	// the current sharer's .share, and a later start is refused on the slot
	// without ever reaching the media plane.
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "alice" || resolved {
		t.Fatalf("in-flight share owner = %q/%v/%v, want alice/false/true", user, resolved, ok)
	}
	for stream, wantAllow := range map[string]bool{
		"alice.share":       true,
		"bob":               true,
		"bob.share":         false,
		"mallory":           false,
		"mallory.share":     false,
		"alice.share.share": false,
		"alice.share.":      false,
		".share":            false,
	} {
		fields := postHook(t, ts, "/hook/on_room_join",
			`{"app":"room-a","stream":`+quoteJSON(stream)+`,"ip":"192.0.2.1","port":1}`)
		allowed := hookCode(t, fields) == 0
		if allowed != wantAllow {
			t.Errorf("hook on_room_join %s allowed=%v, want %v (%v)", stream, allowed, wantAllow, fields)
		}
	}

	writeMsg(t, bob, shareOfferMsg("tx-bob-inflight-busy", shareOfferSDP()))
	var em protocol.ErrorMessage
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeShareBusy || em.TransactionID != "tx-bob-inflight-busy" {
		t.Fatalf("bob share while alice negotiating got %+v, want SHARE_BUSY", em)
	}
	if msgs := collectUntilPong(t, bob, "after-busy"); len(msgs) != 0 {
		t.Errorf("bob got extra frames after busy rejection: %s", msgs)
	}
	if reqs := fake.Requests(); len(reqs) != 1 {
		t.Fatalf("in-flight second start made media calls: %+v", reqs)
	}

	release()
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransactionID != "tx-inflight" {
		t.Fatalf("alice share_answer = %+v, want share_answer echoing tx-inflight", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))
	if hs := fake.HookState(); !hs.Consulted || !hs.Allowed || hs.App != "room-a" || hs.Stream != "alice.share" {
		t.Errorf("share negotiate hook state = %+v, want alice.share allowed", hs)
	}
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("share start made %d requests, want 3 (negotiate + 2 binds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "alice.share" {
		t.Errorf("share negotiate query = %v, want room-a/alice.share", q)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webRoomBinding")
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestShareStartBusyLeavesMeetingMediaAndShareStateIntact(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, aliceAcc := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, bobAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")
	_ = aliceAcc

	writeMsg(t, alice, shareOfferMsg("tx-start", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))
	// 把共享标成已就绪，重复开始不能把它清掉。
	// Mark the share ready; a repeated start must not clear it.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice.share"}`)
	for _, conn := range []*websocket.Conn{alice, bob} {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "alice" || !upd.ShareResolved {
			t.Fatalf("seat_update after .share register = %+v, want alice/true", upd)
		}
	}

	fake.ResetRequests()
	before := srv.rooms.RoomState("room-a")
	// 第二名 Member 开始时槽忙：不触达媒体面，不广播，摄像头/会议状态不动。
	// A second Member starting on a busy slot touches neither the media plane
	// nor the broadcast, and leaves camera/meeting state alone.
	writeMsg(t, bob, shareOfferMsg("tx-bob-busy", shareOfferSDP()))
	var em protocol.ErrorMessage
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeShareBusy || em.TransactionID != "tx-bob-busy" {
		t.Fatalf("bob share_start got %+v, want SHARE_BUSY", em)
	}
	if msgs := collectUntilPong(t, bob, "after-bob-busy"); len(msgs) != 0 {
		t.Errorf("bob got extra frames after SHARE_BUSY: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "after-bob-busy-a"); len(msgs) != 0 {
		t.Errorf("alice got frames from bob's SHARE_BUSY: %s", msgs)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("busy share_start made media requests: %+v", reqs)
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "alice" || !resolved {
		t.Errorf("share owner after bob busy = %q/%v/%v, want alice/true/true", user, resolved, ok)
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict != "" {
		t.Errorf("alice.share denied after bob busy: %s", verdict)
	}
	if verdict := srv.rooms.PublishGate("room-a", "bob.share"); verdict == "" {
		t.Error("bob.share allowed after bob busy")
	}
	if verdict := srv.rooms.PublishGate("room-a", "bob"); verdict != "" {
		t.Errorf("bob own stream denied after busy rejection: %s", verdict)
	}
	after := srv.rooms.RoomState("room-a")
	if after == nil || after.ShareUserID != before.ShareUserID || after.ShareResolved != before.ShareResolved || after.HostUserID != before.HostUserID {
		t.Errorf("room state changed after busy start: before=%+v after=%+v", before, after)
	}
	for seat, st := range before.Seats {
		if after.Seats[seat] != st {
			t.Errorf("seat %d changed after busy start: %+v -> %+v", seat, st, after.Seats[seat])
		}
	}
	// bob 的主连接仍处于已协商状态：再发主 offer 仍被拒绝，不产生媒体调用。
	// Bob's meeting connection is still negotiated: a repeat main offer is
	// still refused without any media-plane call.
	writeMsg(t, bob, offerMsg("tx-bob-offer", testkit.OfferFor(bobAcc.Layout)))
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-bob-offer" {
		t.Fatalf("bob repeat main offer got %+v, want INVALID_ARGUMENT", em)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("repeat main offer made media requests: %+v", reqs)
	}

	// 已经在共享的 Member 自己再开始一次，也是 SHARE_BUSY，原共享与就绪标志
	// 保持不动；之后停止仍删掉原来那条共享传输。
	// The active sharer repeating share_start is also SHARE_BUSY and leaves the
	// original share and ready flag intact; stopping still deletes the original
	// share transport.
	writeMsg(t, alice, shareOfferMsg("tx-alice-busy", shareOfferSDP()))
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeShareBusy || em.TransactionID != "tx-alice-busy" {
		t.Fatalf("alice repeat share_start got %+v, want SHARE_BUSY", em)
	}
	writeMsg(t, alice, shareOfferMsg("tx-alice-busy-bad", "not even sdp"))
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeShareBusy {
		t.Fatalf("malformed repeat share_start got %+v, want SHARE_BUSY", em)
	}
	if msgs := collectUntilPong(t, alice, "after-alice-busy"); len(msgs) != 0 {
		t.Errorf("alice got frames after own busy repeat: %s", msgs)
	}
	if msgs := collectUntilPong(t, bob, "after-alice-busy-b"); len(msgs) != 0 {
		t.Errorf("bob got frames after alice's busy repeat: %s", msgs)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("self-repeat share_start made media requests: %+v", reqs)
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "alice" || !resolved {
		t.Errorf("share owner after self-repeat = %q/%v/%v, want alice/true/true", user, resolved, ok)
	}
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop})
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("stop after busy repeats made %d requests, want 3 (delete + 2 rebinds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-3" || q.Get("token") != "token-3" {
		t.Errorf("stop delete query = %v, want original share transport-3/token-3", q)
	}
}

func TestShareStartUnjoinedAndUnnegotiatedLeaveNoTrace(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	fake.ResetRequests()

	unjoined := dialWS(t, ts)
	writeMsg(t, unjoined, shareOfferMsg("tx-unjoined", shareOfferSDP()))
	var em protocol.ErrorMessage
	readMsg(t, unjoined, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-unjoined" {
		t.Fatalf("unjoined share_start got %+v, want INVALID_ARGUMENT", em)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("unjoined share_start made media requests: %+v", reqs)
	}

	pending := dialWS(t, ts)
	writeMsg(t, pending, joinMsg("tx-pending-join", "room-a", "pending"))
	var pacc protocol.JoinAccept
	readMsg(t, pending, &pacc)
	fake.ResetRequests()
	writeMsg(t, pending, shareOfferMsg("tx-pending-share", shareOfferSDP()))
	readMsg(t, pending, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-pending-share" {
		t.Fatalf("unnegotiated share_start got %+v, want INVALID_ARGUMENT", em)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("unnegotiated share_start made media requests: %+v", reqs)
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("unnegotiated share_start claimed slot = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	if verdict := srv.rooms.PublishGate("room-a", "pending.share"); verdict == "" {
		t.Error("unnegotiated start left pending.share publishable")
	}

	left := dialWS(t, ts)
	writeMsg(t, left, joinMsg("tx-left-join", "room-left", "lefty"))
	var leftAcc protocol.JoinAccept
	readMsg(t, left, &leftAcc)
	writeMsg(t, left, offerMsg("tx-left-offer", testkit.OfferFor(leftAcc.Layout)))
	var leftAns protocol.Answer
	readMsg(t, left, &leftAns)
	collectUntilPong(t, left, "drain-left")
	leaveAndSync(t, left)
	fake.ResetRequests()
	writeMsg(t, left, shareOfferMsg("tx-after-leave", shareOfferSDP()))
	readMsg(t, left, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-after-leave" {
		t.Fatalf("share_start after leave got %+v, want INVALID_ARGUMENT", em)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("share_start after leave made media requests: %+v", reqs)
	}
	if snap := srv.rooms.RoomState("room-left"); snap != nil {
		t.Errorf("room-left survived last leave: %+v", snap)
	}
}

func TestShareFailureAfterNewShareDoesNotDeleteOrOverwrite(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	fake.ResetRequests()
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer release()
	fake.SetHoldNextNegotiateStream("alice.share", hold)

	writeMsg(t, alice, shareOfferMsg("tx-old", shareOfferSDP()))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)

	// 在飞期间旧共享被停掉，槽放空并进入新一代；随后 bob 建立新的共享。
	// While the old start is in flight the share is stopped, freeing the slot at
	// a new generation; bob then establishes a new share.
	if _, _, _, err := srv.rooms.StopShare("room-a", "alice"); err != nil {
		t.Fatalf("stop in-flight claim: %v", err)
	}
	writeMsg(t, bob, shareOfferMsg("tx-bob", shareOfferSDP()))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 2)
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodShareAnswer || bobAns.TransportID != "transport-3" {
		t.Fatalf("bob share_answer = %+v, want share_answer transport-3", bobAns)
	}
	// bob 的开始会广播 seat_update 给 bob 和 alice（alice 的读循环还卡在旧
	// handler 里，排进 outbox）。
	// Bob's start broadcasts seat_update to bob and alice (alice's read loop is
	// still parked in the old handler, so its frame queues in the outbox).
	readShareSeatUpdate(t, firstMessage(t, bob))

	reqsBeforeRelease := fake.Requests()
	if len(reqsBeforeRelease) != 4 {
		t.Fatalf("before releasing old start media saw %d requests, want 4 (old negotiate + bob negotiate + 2 binds): %+v", len(reqsBeforeRelease), reqsBeforeRelease)
	}
	bindsBefore := fakeplane.Filter(reqsBeforeRelease, "POST", "/index/api/webRoomBinding")
	if len(bindsBefore) != 2 {
		t.Fatalf("bob start binds = %d, want 2", len(bindsBefore))
	}

	release()
	// 旧开始恢复：删自己刚建的 transport-4，不碰 bob 的 transport-3，也不
	// 重绑覆盖 bob 已写下的共享行。
	// The old start resumes: it deletes only its own freshly built transport-4,
	// leaves bob's transport-3 alone, and rebinds nothing over bob's rows.
	waitForMedia(t, fake, "DELETE", "/index/api/delete_webrtc", 1)
	rawMsgs := collectUntilPong(t, alice, "after-old")
	foundError := false
	for _, raw := range rawMsgs {
		var em protocol.ErrorMessage
		if err := json.Unmarshal(raw, &em); err == nil && em.Method == protocol.MethodError && em.Code == protocol.ErrCodeZLMError && em.TransactionID == "tx-old" {
			foundError = true
		}
	}
	if !foundError {
		t.Fatalf("old start got frames %s, want ZLM_ERROR echoing tx-old", rawMsgs)
	}
	reqs := fake.Requests()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 || deletes[0].Query.Get("id") != "transport-4" || deletes[0].Query.Get("token") != "token-4" {
		t.Fatalf("old rollback deletes = %+v, want only transport-4/token-4", deletes)
	}
	bindsAfter := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(bindsAfter) != 2 {
		t.Fatalf("old rollback issued extra binds: before=%d after=%d", len(bindsBefore), len(bindsAfter))
	}
	for i, b := range bindsAfter {
		row := shareRowOf(t, b.Body)
		bodyID := struct {
			ID string `json:"id"`
		}{}
		_ = json.Unmarshal([]byte(b.Body), &bodyID)
		if bodyID.ID == "transport-1" {
			if row.RTPID == nil || *row.RTPID != "bob.share" || row.Stream == nil || *row.Stream != "bob.share" {
				t.Errorf("bind %d transport-1 share row = %+v, want bob.share", i, row)
			}
		}
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "bob" {
		t.Errorf("share owner after old failure = %q, want bob", user)
	}
	if verdict := srv.rooms.PublishGate("room-a", "bob.share"); verdict != "" {
		t.Errorf("bob.share denied after old failure: %s", verdict)
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share allowed after old failure")
	}
	if msgs := collectUntilPong(t, bob, "after-old-bob"); len(msgs) != 0 {
		t.Errorf("bob received extra frames from old failure: %s", msgs)
	}

	// bob 的共享仍然完整：停止时删掉的是他的 transport-3。
	// Bob's share is still intact: stopping deletes his transport-3.
	writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop})
	readShareSeatUpdate(t, firstMessage(t, bob))
	reqs = fake.Requests()
	deletes = fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 2 || deletes[1].Query.Get("id") != "transport-3" || deletes[1].Query.Get("token") != "token-3" {
		t.Fatalf("bob stop delete = %+v, want transport-3/token-3 as second delete", deletes)
	}
}

func TestShareStopAndNewStartBindsAreOrdered(t *testing.T) {
	fake := fakeplane.New(t)
	_, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")
	writeMsg(t, alice, shareOfferMsg("tx-start", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	fake.ResetRequests()
	holdDelete := make(chan struct{})
	var closeOnce sync.Once
	releaseDelete := func() { closeOnce.Do(func() { close(holdDelete) }) }
	defer func() {
		releaseDelete()
		fake.SetHoldDelete(nil)
	}()
	fake.SetHoldDelete(holdDelete)

	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop})
	waitForMedia(t, fake, "DELETE", "/index/api/delete_webrtc", 1)

	// 停止还卡在删除旧共享传输时，bob 立刻开始新的共享。停止的旧空共享
	// 绑定不能落在 bob 的新绑定之后。
	// While the stop is still stuck deleting the old share transport, bob starts
	// a new share right away. The stop's stale empty binds must not land after
	// bob's active binds.
	writeMsg(t, bob, shareOfferMsg("tx-bob-start", shareOfferSDP()))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)

	releaseDelete()
	msgs := collectUntilPong(t, bob, "sync-bob")
	foundAnswer := false
	for _, raw := range msgs {
		var a protocol.Answer
		if err := json.Unmarshal(raw, &a); err == nil && a.Method == protocol.MethodShareAnswer && a.TransactionID == "tx-bob-start" {
			foundAnswer = true
		}
	}
	if !foundAnswer {
		t.Fatalf("bob frames %s did not include share_answer tx-bob-start", msgs)
	}
	waitForCondition(t, "bob stop+start completion", func() bool {
		return fakeplane.Count(fake.Requests(), "POST", "/index/api/webRoomBinding") == 4
	})
	binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webRoomBinding")
	if len(binds) != 4 {
		t.Fatalf("got %d binds, want 4 (stop restore + start active): %+v", len(binds), binds)
	}
	// 最后两张必须是 bob 开始的整表：alice 传输的 share 行指向 bob.share，
	// bob 自己的 share 行为空声明。
	// The last two must be bob's start tables: alice's transport carries
	// bob.share while bob's own row stays an empty declaration.
	lastTwo := binds[2:]
	sawAliceActive := false
	sawBobOwnEmpty := false
	for _, b := range lastTwo {
		var in struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(b.Body), &in)
		row := shareRowOf(t, b.Body)
		switch in.ID {
		case "transport-1":
			if row.RTPID == nil || *row.RTPID != "bob.share" || row.Stream == nil || *row.Stream != "bob.share" {
				t.Errorf("alice transport final share row = %+v, want bob.share", row)
			} else {
				sawAliceActive = true
			}
		case "transport-2":
			if row.RTPID != nil || row.Stream != nil {
				t.Errorf("bob transport final share row = %+v, want empty", row)
			} else {
				sawBobOwnEmpty = true
			}
		}
	}
	if !sawAliceActive || !sawBobOwnEmpty {
		t.Fatalf("final bind tables were not bob's active start: %+v", binds)
	}
	// 停止的广播（空共享）先于 bob 开始的广播（bob 共享）到达 alice 与 bob。
	// The stop snapshot (empty share) arrives before bob's start snapshot (bob
	// sharing) on both clients.
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob} {
		other := collectUntilPong(t, conn, "sync-"+name)
		lastShare := ""
		for _, raw := range other {
			var upd shareSeatUpdate
			if err := json.Unmarshal(raw, &upd); err == nil && upd.Method == protocol.MethodSeatUpdate {
				lastShare = upd.ShareUserID
			}
		}
		if lastShare != "bob" {
			t.Errorf("%s last seat_update share = %q, want bob; frames=%s", name, lastShare, other)
		}
	}
}

func TestTakeoverWaitsForShareBindWaveThenClearsEmptyRows(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	fake.ResetRequests()
	holdBind := make(chan struct{})
	var closeOnce sync.Once
	releaseBind := func() { closeOnce.Do(func() { close(holdBind) }) }
	defer releaseBind()
	fake.SetHoldNextBindFor("transport-2", holdBind)

	writeMsg(t, alice, shareOfferMsg("tx-old", shareOfferSDP()))
	// alice 的共享开始完成协商和第一张 bind，卡在给 bob 的第二张 bind 上。
	// Alice's share start finishes negotiate and the first bind, then parks on
	// the second bind for bob.
	waitForMedia(t, fake, "POST", "/index/api/webRoomBinding", 2)
	// 第二张 bind 已经记录在案，但请求处理器还卡在闸门上。共享绑定波与接管
	// 共享清空在同一把共享迁移锁内串行：接管要等旧绑定波完成，再立即重绑
	// 空共享行并广播，最后才让新连接入会。
	// The second bind is recorded, while its handler is held at the gate. The
	// share bind wave and the takeover's share clear serialize on the same
	// share-transition lock: the takeover waits for the old bind wave, then
	// immediately rebinds empty share rows and broadcasts, and only then admits
	// the new connection.
	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx-takeover", "room-a", "alice"))
	releaseBind()
	var againAcc protocol.JoinAccept
	readMsg(t, again, &againAcc)
	if againAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("takeover join got %+v, want join_accept", againAcc)
	}

	// 接管已在入会时立即清空共享并重绑了 bob 的空共享行；随后新连接 offer
	// 按空共享状态绑定自己的整表，不会把旧 alice.share 行写回去。
	// The takeover cleared the share on admission and rebound bob's empty share
	// row right away; the new connection's offer then binds its own whole table
	// against the cleared state and never writes the old alice.share row back.
	writeMsg(t, again, offerMsg("tx-offer", testkit.OfferFor(againAcc.Layout)))
	var againAns protocol.Answer
	readMsg(t, again, &againAns)
	if againAns.Method != protocol.MethodAnswer {
		t.Fatalf("takeover answer = %+v, want answer", againAns)
	}
	own := readShareSeatUpdate(t, firstMessage(t, again))
	if own.ShareUserID != "" || own.ShareResolved {
		t.Errorf("new alice initial table share = %q/%v, want cleared", own.ShareUserID, own.ShareResolved)
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Fatalf("share owner after takeover = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share publishable after takeover")
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice"); verdict != "" {
		t.Errorf("alice own stream denied after takeover: %s", verdict)
	}

	reqs := fake.Requests()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	// 一条是接管删旧会议传输 transport-1；一条是接管清共享槽删旧共享传输
	// transport-3。不能删到新连接的 transport-4。
	// One is the takeover deleting the old meeting transport-1; one is the
	// takeover clearing the share slot and deleting the old share transport-3.
	// It must not delete the new connection's transport-4.
	deleteIDs := map[string]bool{}
	for _, d := range deletes {
		deleteIDs[d.Query.Get("id")] = true
	}
	if !deleteIDs["transport-1"] || !deleteIDs["transport-3"] || deleteIDs["transport-4"] {
		t.Errorf("delete ids = %v, want transport-1 and transport-3 but not transport-4", deleteIDs)
	}

	// 最后一张绑定必须是新连接入会后按空共享状态写下的整表：bob 自己的新
	// transport-4 与 alice 的 transport-4 共享行都为空。旧共享绑定波写的
	// alice.share 行不能成为最终状态。
	// The last binds must be the new connection's post-entry tables in the
	// cleared share state: bob's transport-2 and alice's transport-4 share rows
	// are both empty. The old share bind wave's alice.share row cannot survive
	// as the final state.
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) < 5 {
		t.Fatalf("got %d binds, want at least 5 (old 2 + takeover clear 1 + new offer 2): %+v", len(binds), binds)
	}
	lastRow := map[string]shareRow{}
	for _, b := range binds {
		var in struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(b.Body), &in)
		lastRow[in.ID] = shareRowOf(t, b.Body)
	}
	for _, id := range []string{"transport-2", "transport-4"} {
		row, ok := lastRow[id]
		if !ok {
			t.Fatalf("no bind for %s: %+v", id, binds)
		}
		if row.SeatID != "share" || row.RTPID != nil || row.Stream != nil {
			t.Errorf("final bind %s share row = %+v, want empty declaration", id, row)
		}
	}

	// 新 alice 也必须收到空共享快照。bob 收到接管清空后的空共享更新。
	// The new alice must also receive an empty-share snapshot, and bob receives
	// the cleared update from the takeover.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	sawBobEmptyShare := false
	for _, raw := range bobMsgs {
		var upd shareSeatUpdate
		if err := json.Unmarshal(raw, &upd); err == nil && upd.Method == protocol.MethodSeatUpdate {
			if upd.ShareUserID == "" && !upd.ShareResolved {
				sawBobEmptyShare = true
			}
		}
	}
	if !sawBobEmptyShare {
		t.Errorf("bob frames %s never got an empty-share seat_update", bobMsgs)
	}
}

func TestLeaveShareSlotTransitionOrdersBeforeNewStartBinds(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "drain-"+name)
	}

	writeMsg(t, alice, shareOfferMsg("tx-alice-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("alice share_start = %+v, want share_answer", ans)
	}
	for _, conn := range []*websocket.Conn{alice, bob, carol} {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "alice" {
			t.Fatalf("initial share seat_update = %+v, want alice", upd)
		}
	}
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "drain-after-start-"+name)
	}
	fake.ResetRequests()

	// 共享者离开的第一条删除卡住时，另一位 Member 立即开始新共享：协商先跑，
	// 但提交与整表重绑必须等离开把空共享行写完之后再落。
	// While the sharer's leave is parked on its first delete, another Member
	// starts a new share right away: negotiation runs, but commit and
	// whole-table rebinds wait until the leave has written the empty rows.
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer func() {
		release()
		fake.SetHoldDelete(nil)
	}()
	fake.SetHoldDelete(hold)

	writeMsg(t, alice, map[string]any{"method": protocol.MethodLeave})
	waitForMedia(t, fake, "DELETE", "/index/api/delete_webrtc", 1)
	writeMsg(t, bob, shareOfferMsg("tx-bob-share", shareOfferSDP()))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)
	if binds := fakeplane.Count(fake.Requests(), "POST", "/index/api/webRoomBinding"); binds != 0 {
		t.Fatalf("new start bound %d tables while leave still held the share lock: %+v", binds, fake.Requests())
	}

	release()
	waitForCondition(t, "leave and new start binds", func() bool {
		if fakeplane.Count(fake.Requests(), "POST", "/index/api/webRoomBinding") != 4 {
			return false
		}
		user, _, ok := srv.rooms.ShareOwner("room-a")
		return ok && user == "bob"
	})
	binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webRoomBinding")
	if len(binds) != 4 {
		t.Fatalf("got %d binds, want 4 (leave empty + bob active): %+v", len(binds), binds)
	}
	// 最后的绑定必须是 bob 生效后的整表：bob 自己的 share 行为空声明，carol
	// 的 share 行指向 bob.share；离开的空绑定在它们之前。
	// The final binds must be bob's active tables: bob's own share row is an
	// empty declaration while carol's points at bob.share; the leave's empty
	// binds come before them.
	sawBobOwn := false
	sawCarolActive := false
	for i, b := range binds {
		var in struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(b.Body), &in)
		row := shareRowOf(t, b.Body)
		if i < 2 {
			if row.RTPID != nil || row.Stream != nil {
				t.Errorf("leave bind %d %s share row = %+v, want empty", i, in.ID, row)
			}
			continue
		}
		switch in.ID {
		case "transport-2":
			if row.RTPID != nil || row.Stream != nil {
				t.Errorf("bob active bind share row = %+v, want empty own row", row)
			} else {
				sawBobOwn = true
			}
		case "transport-3":
			if row.RTPID == nil || *row.RTPID != "bob.share" || row.Stream == nil || *row.Stream != "bob.share" {
				t.Errorf("carol active bind share row = %+v, want bob.share", row)
			} else {
				sawCarolActive = true
			}
		default:
			t.Errorf("unexpected bind transport %q", in.ID)
		}
	}
	if !sawBobOwn || !sawCarolActive {
		t.Errorf("final active binds missing: bobOwn=%v carolActive=%v binds=%+v", sawBobOwn, sawCarolActive, binds)
	}

	// bob 与 carol 都看到 leave 的空共享更新之后，最后一条 seat_update 回到
	// bob 的共享。
	// Bob and carol see the leave's empty-share update, with the last
	// seat_update naming bob as the sharer.
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		msgs := collectUntilPong(t, conn, "sync-"+name)
		lastShare := ""
		for _, raw := range msgs {
			var upd shareSeatUpdate
			if err := json.Unmarshal(raw, &upd); err == nil && upd.Method == protocol.MethodSeatUpdate && upd.ShareUserID != "" {
				lastShare = upd.ShareUserID
			} else if err == nil && upd.Method == protocol.MethodSeatUpdate && upd.ShareUserID == "" {
				lastShare = ""
			}
		}
		if lastShare != "bob" {
			t.Errorf("%s last non-empty share in seat_updates = %q, want bob; frames=%s", name, lastShare, msgs)
		}
	}
}
