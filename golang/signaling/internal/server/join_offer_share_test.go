package server

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

type bindShareSummary struct {
	transportID string
	row         shareRow
}

func bindSummaries(t *testing.T, reqs []fakeplane.Request) []bindShareSummary {
	t.Helper()
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	out := make([]bindShareSummary, 0, len(binds))
	for _, b := range binds {
		var body struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(b.Body), &body); err != nil {
			t.Fatalf("bind body %s: %v", b.Body, err)
		}
		out = append(out, bindShareSummary{transportID: body.ID, row: shareRowOf(t, b.Body)})
	}
	return out
}

// 入会 offer 在协商期间若另一位 Member 开始了共享，放行后的整表绑定必须用锁内最新
// 的共享状态重算：共享者自己空行，其余 Member 指向共享者的 .share。
// If another Member starts a share while a join offer is negotiating, the whole-table
// binds after release must be recomputed from the latest share state under the share
// lock: the sharer's own row is empty and the other Member points at the sharer's .share.
func TestJoinOfferBindsShareStartedWhileNegotiating(t *testing.T) {
	fake := fakeplane.New(t)
	_, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	collectUntilPong(t, alice, "drain-alice")

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)

	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer release()
	fake.SetHoldNextNegotiateStream("bob", hold)
	fake.ResetRequests()

	writeMsg(t, bob, offerMsg("tx-bob-offer", testkit.OfferFor(bobAcc.Layout)))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)

	// Bob 的协商被按在媒体面里时，alice 完整地开始共享：协商、绑定、应答与广播都会
	// 在 Bob 放行前完成。
	// While Bob's negotiation is held in the media plane, alice starts a share end to
	// end: negotiation, binds, answer and broadcast all finish before Bob is released.
	writeMsg(t, alice, shareOfferMsg("tx-alice-share", shareOfferSDP()))
	var shareAns protocol.Answer
	readMsg(t, alice, &shareAns)
	if shareAns.Method != protocol.MethodShareAnswer {
		t.Fatalf("alice share_start got %+v, want share_answer", shareAns)
	}
	if upd := readShareSeatUpdate(t, firstMessage(t, alice)); upd.ShareUserID != "alice" {
		t.Fatalf("alice share seat_update = %+v, want alice", upd)
	}
	// Bob 已入会但 offer 还挂着：共享开始的广播会进他的 outbox。
	// Bob is already admitted while his offer hangs: the share-start broadcast reaches
	// his outbox.
	if upd := readShareSeatUpdate(t, firstMessage(t, bob)); upd.ShareUserID != "alice" {
		t.Fatalf("bob queued share seat_update = %+v, want alice", upd)
	}

	release()
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer {
		t.Fatalf("bob offer got %+v, want answer", bobAns)
	}
	if upd := readShareSeatUpdate(t, firstMessage(t, bob)); upd.ShareUserID != "alice" {
		t.Fatalf("bob post-answer seat_update = %+v, want share_user_id alice", upd)
	}

	binds := bindSummaries(t, fake.Requests())
	last := map[string]shareRow{}
	for _, b := range binds {
		last[b.transportID] = b.row
	}
	bobRow, ok := last[bobAns.TransportID]
	if !ok {
		t.Fatalf("no bind for bob's transport %s: %+v", bobAns.TransportID, binds)
	}
	if bobRow.RTPID == nil || *bobRow.RTPID != "alice.share" || bobRow.Stream == nil || *bobRow.Stream != "alice.share" {
		t.Errorf("bob final share row = %+v, want alice.share", bobRow)
	}
	aliceRow, ok := last["transport-1"]
	if !ok {
		t.Fatalf("no bind for alice's transport-1: %+v", binds)
	}
	if aliceRow.RTPID != nil || aliceRow.Stream != nil {
		t.Errorf("alice final share row = %+v, want empty own row", aliceRow)
	}
}

// 入会 offer 协商前读到共享，协商期间共享结束：放行后的整表绑定必须用锁内最新状态
// 重算，不能把已经停掉的 .share 行写回媒体面。
// A join offer read an active share before negotiating and the share stops while it
// negotiates: the binds after release must be recomputed from the latest state under
// the lock and must not write the stopped .share row back to the media plane.
func TestJoinOfferClearsShareStoppedWhileNegotiating(t *testing.T) {
	fake := fakeplane.New(t)
	_, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	writeMsg(t, alice, shareOfferMsg("tx-alice-share", shareOfferSDP()))
	var shareAns protocol.Answer
	readMsg(t, alice, &shareAns)
	if shareAns.Method != protocol.MethodShareAnswer {
		t.Fatalf("alice share_start got %+v, want share_answer", shareAns)
	}
	if upd := readShareSeatUpdate(t, firstMessage(t, alice)); upd.ShareUserID != "alice" {
		t.Fatalf("alice share seat_update = %+v, want alice", upd)
	}

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)

	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer release()
	fake.SetHoldNextNegotiateStream("bob", hold)
	fake.ResetRequests()

	writeMsg(t, bob, offerMsg("tx-bob-offer", testkit.OfferFor(bobAcc.Layout)))
	waitForMedia(t, fake, "POST", "/index/api/webrtc", 1)

	// Bob 的协商被按在媒体面里时共享者自己停止了共享。
	// The sharer stops the share while Bob's negotiation is held in the media plane.
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-alice-stop"})
	if upd := readShareSeatUpdate(t, firstMessage(t, alice)); upd.ShareUserID != "" {
		t.Fatalf("alice stop seat_update = %+v, want empty share", upd)
	}
	if upd := readShareSeatUpdate(t, firstMessage(t, bob)); upd.ShareUserID != "" {
		t.Fatalf("bob queued stop seat_update = %+v, want empty share", upd)
	}

	release()
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer {
		t.Fatalf("bob offer got %+v, want answer", bobAns)
	}
	if upd := readShareSeatUpdate(t, firstMessage(t, bob)); upd.ShareUserID != "" || upd.ShareResolved {
		t.Fatalf("bob post-answer seat_update = %+v, want empty share", upd)
	}

	binds := bindSummaries(t, fake.Requests())
	last := map[string]shareRow{}
	for _, b := range binds {
		last[b.transportID] = b.row
	}
	for _, id := range []string{"transport-1", bobAns.TransportID} {
		row, ok := last[id]
		if !ok {
			t.Fatalf("no bind for %s: %+v", id, binds)
		}
		if row.RTPID != nil || row.Stream != nil {
			t.Errorf("%s final share row = %+v, want empty after share stopped", id, row)
		}
	}
}
