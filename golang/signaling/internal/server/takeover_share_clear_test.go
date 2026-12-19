package server

import (
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// 普通 Member 被 Takeover 且随后不发 offer 时，其他成员也必须立即看到空 Share
// 与当前 Host 的录制预览，媒体面剩余成员的 share 行也要立即重绑为空。
// When an ordinary Member is taken over and the new connection sends no offer,
// the other Members must still see the cleared share and the current Host's
// recording preview immediately, and the media plane's remaining share rows must
// be rebound empty right away.
func TestTakeoverShareClearNotifiesAndDeliversPreviewBeforeOffer(t *testing.T) {
	fake, srv, ts, conns := newRecordShareRoom(t)
	alice, carol := conns["alice"], conns["carol"]
	startShareFor(t, conns, "bob", "tx-share")
	resolveShareFor(t, ts, "bob", conns)
	beginShareRecording(t, conns, "alice", "bob")
	fake.ResetRequests()

	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx-takeover", "room-a", "bob"))
	var acc protocol.JoinAccept
	readMsg(t, again, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("takeover join got %+v, want join_accept", acc)
	}

	// 新连接还没发 offer：留下的 Host alice 已经收到清空 Share 的更新与预览，
	// carol 收到清空 Share 的更新且没有文件。
	// The new connection has not offered yet: remaining Host alice already gets
	// the cleared-share update with the preview, and carol gets the cleared update
	// without a file.
	aliceFrame := assertShareEndedFrame(t, nextFrame(t, alice), "bob")
	if aliceFrame.HostUserID != "alice" {
		t.Errorf("host after takeover = %q, want alice", aliceFrame.HostUserID)
	}
	if aliceFrame.RecordFile == nil {
		t.Fatal("alice preview frame has no record_file before the new connection offers")
	}
	fetchPreviewFile(t, ts, aliceFrame.RecordFile.URL)
	assertShareEndedFrame(t, nextFrame(t, carol), "")
	if msgs := collectUntilPong(t, again, "no-premature-table"); len(msgs) != 0 {
		t.Fatalf("new connection got frames before its offer: %s", msgs)
	}

	// 媒体面：先停录再删共享传输；剩余成员的 share 行已重绑为空。
	// Media plane: stop recording before deleting the share transport, and the
	// remaining Members' share rows are already rebound empty.
	assertStopRecordBeforeDelete(t, fake, "bob.share", "transport-4", "token-4")
	requireSharePreviewToList(t, fake, "bob.share")
	binds := bindSummaries(t, fake.Requests())
	if len(binds) == 0 {
		t.Fatalf("takeover cleared share but did not rebind remaining Members: %+v", fake.Requests())
	}
	for _, b := range binds {
		if b.row.SeatID != "share" || b.row.RTPID != nil || b.row.Stream != nil {
			t.Errorf("immediate takeover bind for %s = %+v, want empty share row", b.transportID, b.row)
		}
	}
	if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.ShareUserID != "" || snap.ShareResolved || snap.RecordingUserID != "" || snap.RecordingShare {
		t.Fatalf("snapshot after takeover = %+v, want share and recording cleared", snap)
	}

	// 新连接发一份坏 offer：只回错误，不会重发预览或清空广播，也不会丢 Host 的
	// 预览。
	// The new connection sends a bad offer: it only gets an error, without a
	// duplicate preview or clearing broadcast, and the Host preview is not lost.
	writeMsg(t, again, offerMsg("tx-bad-offer", "v=0\r\n"))
	var em protocol.ErrorMessage
	readMsg(t, again, &em)
	if em.Code != protocol.ErrCodeBadLayout {
		t.Fatalf("bad offer after takeover got %+v, want BAD_LAYOUT", em)
	}
	if msgs := collectUntilPong(t, alice, "after-bad-offer-alice"); len(msgs) != 0 {
		t.Fatalf("bad offer re-broadcast to alice: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "after-bad-offer-carol"); len(msgs) != 0 {
		t.Fatalf("bad offer re-broadcast to carol: %s", msgs)
	}

	// 再发合法 offer：新连接拿到自己的空 Share 初始表，其他人不重复收广播或预览。
	// A valid offer afterwards: the new connection gets its own empty-share initial
	// table, while the others receive no duplicate broadcast or preview.
	writeMsg(t, again, offerMsg("tx-good-offer", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, again, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("valid offer after takeover got %+v, want answer", ans)
	}
	own := readRecordShareFrame(t, nextFrame(t, again))
	if own.ShareUserID != "" || own.ShareResolved || own.RecordingUserID != "" || own.RecordingShare != nil || own.RecordFile != nil {
		t.Errorf("new connection initial table = %+v, want empty share with no recording fields", own)
	}
	if msgs := collectUntilPong(t, alice, "after-good-offer-alice"); len(msgs) != 0 {
		t.Fatalf("new offer re-broadcast to alice: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "after-good-offer-carol"); len(msgs) != 0 {
		t.Fatalf("new offer re-broadcast to carol: %s", msgs)
	}
}

// Host 自身被 Takeover 时，其他成员仍立即收到空 Share 更新；预览保留给新 Host
// 连接，在新连接 offer 完成后才随它自己的初始表交给它。
// When the Host itself is taken over, the other Members still get the cleared
// share update immediately; the preview stays with the new Host connection and
// is handed over in its own initial table once that connection offers.
func TestTakeoverHostSharerNotifiesOthersImmediatelyAndKeepsPreviewForNewHost(t *testing.T) {
	fake, srv, ts, conns := newRecordShareRoom(t)
	bob, carol := conns["bob"], conns["carol"]
	startShareFor(t, conns, "alice", "tx-share")
	resolveShareFor(t, ts, "alice", conns)
	beginShareRecording(t, conns, "alice", "alice")
	fake.ResetRequests()

	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx-takeover-host", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, again, &acc)

	// 其他成员立即看到空 Share，且没有预览；新 Host 连接在 offer 前不收到帧。
	// The other Members immediately see the cleared share without a preview, and
	// the new Host connection gets no frame before its offer.
	assertShareEndedFrame(t, nextFrame(t, bob), "")
	assertShareEndedFrame(t, nextFrame(t, carol), "")
	if msgs := collectUntilPong(t, again, "host-no-premature"); len(msgs) != 0 {
		t.Fatalf("new Host connection got frames before offer: %s", msgs)
	}
	assertStopRecordBeforeDelete(t, fake, "alice.share", "transport-4", "token-4")
	for _, b := range bindSummaries(t, fake.Requests()) {
		if b.row.RTPID != nil || b.row.Stream != nil {
			t.Errorf("immediate takeover bind for %s = %+v, want empty share row", b.transportID, b.row)
		}
	}
	fake.ResetRequests()

	// 新 Host 先发一份坏 offer：只回错误，不影响其他成员已收到的空共享更新，
	// 预览仍留在新连接上，随后合法 offer 成功时再交给它。
	// The new Host first sends a bad offer: it only gets an error and does not
	// disturb the empty-share update the others already received; the preview
	// stays pending on the new connection for the valid offer that follows.
	writeMsg(t, again, offerMsg("tx-host-bad", "v=0\r\n"))
	var em protocol.ErrorMessage
	readMsg(t, again, &em)
	if em.Code != protocol.ErrCodeBadLayout {
		t.Fatalf("bad Host offer got %+v, want BAD_LAYOUT", em)
	}
	for _, conn := range []*websocket.Conn{bob, carol} {
		if msgs := collectUntilPong(t, conn, "host-after-bad"); len(msgs) != 0 {
			t.Fatalf("bad Host offer re-broadcast to others: %s", msgs)
		}
	}

	writeMsg(t, again, offerMsg("tx-host-offer", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, again, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("new Host offer got %+v, want answer", ans)
	}
	own := readRecordShareFrame(t, nextFrame(t, again))
	if own.HostUserID != "alice" || own.ShareUserID != "" {
		t.Errorf("new Host initial table = %+v, want host alice with empty share", own)
	}
	if own.RecordFile == nil || own.RecordFile.UserID != "alice" {
		t.Fatalf("new Host initial table preview = %+v, want alice preview: %+v", own.RecordFile, own)
	}
	fetchPreviewFile(t, ts, own.RecordFile.URL)
	for _, conn := range []*websocket.Conn{bob, carol} {
		if msgs := collectUntilPong(t, conn, "host-after-offer"); len(msgs) != 0 {
			t.Fatalf("others got duplicate takeover frames after offer: %s", msgs)
		}
	}
	if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.HostUserID != "alice" || snap.ShareUserID != "" || snap.RecordingUserID != "" {
		t.Fatalf("snapshot after Host takeover = %+v", snap)
	}
}
