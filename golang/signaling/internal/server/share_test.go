package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// 共享事务契约：已入会且已协商的 Member 才能开始共享；共享连接是同一信令
// 上按需的第二条连接，会议连接不重新协商。槽先占再协商，成功后全员整表
// 重绑、回 share_answer 并广播 seat_update，停止时删除共享传输、重绑为空
// 共享行并广播。
// The share transaction contract: only a joined and negotiated Member may
// start a share; the share connection is an on-demand second connection over
// the same signaling socket and the meeting connection never renegotiates. The
// slot is taken before negotiation, then every Member's whole table is rebound,
// share_answer is sent, and seat_update is broadcast; stopping deletes the
// share transport, rebinds empty share rows, and broadcasts.

func shareOfferSDP() string {
	return testkit.MakeSDP([]testkit.Section{
		{Kind: "video", Mid: "0", Direction: "sendonly"},
		{Kind: "audio", Mid: "1", Direction: "sendonly"},
	})
}

func shareAnswerSDP() string {
	return testkit.MakeSDP([]testkit.Section{
		{Kind: "video", Mid: "0", Direction: "recvonly"},
		{Kind: "audio", Mid: "1", Direction: "recvonly"},
	})
}

func shareOfferMsg(txn, sdp string) map[string]any {
	return map[string]any{"method": protocol.MethodShareStart, "transaction_id": txn, "sdp": sdp}
}

type shareSeatUpdate struct {
	Method        string            `json:"method"`
	TransactionID string            `json:"transaction_id"`
	ShareUserID   string            `json:"share_user_id"`
	ShareResolved bool              `json:"share_resolved"`
	Seats         []seatUpdateEntry `json:"seats"`
}

func readShareSeatUpdate(t *testing.T, raw json.RawMessage) shareSeatUpdate {
	t.Helper()
	var msg shareSeatUpdate
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("seat_update %s: %v", raw, err)
	}
	if msg.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
	return msg
}

func TestShareStartNegotiatesBindsAnswersAndBroadcasts(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	fake.HookBaseURL = ts.URL

	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	// bob 入会推给 alice 的 seat_update 先排干。
	// Drain the seat_update bob's join pushed to alice.
	collectUntilPong(t, alice, "drain-alice")
	collectUntilPong(t, bob, "drain-bob")

	fake.ResetRequests()
	offer := shareOfferSDP()
	writeMsg(t, alice, shareOfferMsg("tx-share", offer))

	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransactionID != "tx-share" {
		t.Fatalf("alice got %+v, want share_answer echoing tx-share", ans)
	}
	if ans.SDP != offer || ans.TransportID != "transport-3" || ans.Token != "token-3" {
		t.Errorf("share_answer = %+v, want share answer/transport-3/token-3", ans)
	}
	aliceUpdate := readShareSeatUpdate(t, firstMessage(t, alice))
	bobUpdate := readShareSeatUpdate(t, firstMessage(t, bob))
	for name, upd := range map[string]shareSeatUpdate{"alice": aliceUpdate, "bob": bobUpdate} {
		if upd.ShareUserID != "alice" || upd.ShareResolved {
			t.Errorf("%s seat_update share = %q/%v, want alice/false", name, upd.ShareUserID, upd.ShareResolved)
		}
		for _, s := range upd.Seats {
			if s.SeatID == "share" {
				t.Errorf("%s seat_update listed share as a Seat: %+v", name, s)
			}
		}
	}

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (negotiate + 2 binds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "alice.share" {
		t.Errorf("share negotiate query = %v, want app=room-a&stream=alice.share", q)
	}
	if fakeplane.TrimForCompare(reqs[0].Body) != fakeplane.TrimForCompare(offer) {
		t.Errorf("share negotiate body = %q, want the share offer", reqs[0].Body)
	}
	if hs := fake.HookState(); !hs.Consulted || !hs.Allowed || hs.App != "room-a" || hs.Stream != "alice.share" {
		t.Errorf("join hook state = %+v, want alice.share allowed", hs)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[2], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"alice","stream":"alice"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":"alice.share","stream":"alice.share"}
	]}`)

	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "alice" || resolved {
		t.Errorf("share owner = %q/%v/%v, want alice/false/true", user, resolved, ok)
	}

	// 共享开始后才入会的人：沿入会 Layout 协商，整表带当前共享行并收到当前
	// 共享状态。
	// A Member joining after the share started negotiates the join Layout,
	// binds the current share row, and receives the current share state.
	carol, carolAcc, carolTable := joinAndNegotiateWithTable(t, ts, "room-a", "carol")
	if len(carolAcc.Layout.Mids) != 8 {
		t.Errorf("carol layout has %d mids, want 8", len(carolAcc.Layout.Mids))
	}
	carolUpdate := readShareSeatUpdate(t, carolTable)
	if carolUpdate.ShareUserID != "alice" || carolUpdate.ShareResolved {
		t.Errorf("carol's initial seat_update share = %q/%v, want alice/false", carolUpdate.ShareUserID, carolUpdate.ShareResolved)
	}
	carolBinds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webRoomBinding")
	foundCarolShare := false
	for _, b := range carolBinds {
		if !strings.Contains(b.Body, `"id":"transport-4"`) {
			continue
		}
		var body struct {
			ID    string `json:"id"`
			Seats []struct {
				SeatID string  `json:"seat_id"`
				RTPID  *string `json:"rtp_id"`
				Stream *string `json:"stream"`
			} `json:"seats"`
		}
		if err := json.Unmarshal([]byte(b.Body), &body); err != nil {
			t.Fatalf("carol bind body: %v", err)
		}
		for _, s := range body.Seats {
			if s.SeatID == "share" {
				foundCarolShare = true
				if s.RTPID == nil || *s.RTPID != "alice.share" || s.Stream == nil || *s.Stream != "alice.share" {
					t.Errorf("carol share row = %+v, want alice.share", s)
				}
			}
		}
	}
	if !foundCarolShare {
		t.Errorf("carol's bind did not declare a share row: %+v", carolBinds)
	}
	_ = carol
}

func TestShareStartGatesBusyAndLint(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	// 未入会的连接不能开始共享。
	// A connection that has not joined cannot start a share.
	unjoined := dialWS(t, ts)
	writeMsg(t, unjoined, shareOfferMsg("tx-unjoined", shareOfferSDP()))
	var em protocol.ErrorMessage
	readMsg(t, unjoined, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-unjoined" {
		t.Fatalf("unjoined share_start got %+v, want INVALID_ARGUMENT", em)
	}

	// 已入会但会议连接还没协商完也不能开始共享。
	// Joined but not yet negotiated cannot start a share either.
	pending := dialWS(t, ts)
	writeMsg(t, pending, joinMsg("tx-pending", "room-a", "pending"))
	var pacc protocol.JoinAccept
	readMsg(t, pending, &pacc)
	writeMsg(t, pending, shareOfferMsg("tx-pending-share", shareOfferSDP()))
	readMsg(t, pending, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-pending-share" {
		t.Fatalf("unnegotiated share_start got %+v, want INVALID_ARGUMENT", em)
	}

	alice, aliceAcc := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")
	_ = aliceAcc

	// 形状或方向不对的共享 offer：不碰媒体面，槽放回，随后合规的开始能成功。
	// A wrong-shaped or wrong-direction share offer never touches the media
	// plane, puts the slot back, and a conforming start afterwards succeeds.
	badCases := []struct {
		name string
		sdp  string
		code string
	}{
		{
			name: "two videos",
			sdp: testkit.MakeSDP([]testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "video", Mid: "1", Direction: "sendonly"},
			}),
			code: protocol.ErrCodeBadLayout,
		},
		{
			name: "mid gap",
			sdp: testkit.MakeSDP([]testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "2", Direction: "sendonly"},
			}),
			code: protocol.ErrCodeBadLayout,
		},
		{
			name: "video recvonly",
			sdp: testkit.MakeSDP([]testkit.Section{
				{Kind: "video", Mid: "0", Direction: "recvonly"},
			}),
			code: protocol.ErrCodeBadDirection,
		},
	}
	for _, c := range badCases {
		t.Run(c.name, func(t *testing.T) {
			fake.ResetRequests()
			writeMsg(t, alice, shareOfferMsg("tx-bad", c.sdp))
			var errMsg protocol.ErrorMessage
			readMsg(t, alice, &errMsg)
			if errMsg.Code != c.code || errMsg.TransactionID != "tx-bad" {
				t.Fatalf("got %+v, want %s echoing tx-bad", errMsg, c.code)
			}
			if n := len(fake.Requests()); n != 0 {
				t.Fatalf("lint-rejected share offer made %d media requests, want 0: %+v", n, fake.Requests())
			}
			if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "" {
				t.Fatalf("slot still owned by %q after lint rejection", user)
			}
		})
	}

	// 协商失败：ZLM_ERROR，槽放回，不留媒体请求（协商除外）。
	// Negotiation failure: ZLM_ERROR, the slot is released, and no media call
	// besides the negotiation was made.
	fake.ResetRequests()
	fake.NegotiateCode = -400
	fake.NegotiateMsg = "share negotiation refused"
	writeMsg(t, alice, shareOfferMsg("tx-neg-fail", shareOfferSDP()))
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeZLMError || em.TransactionID != "tx-neg-fail" {
		t.Fatalf("negotiate failure got %+v, want ZLM_ERROR echoing tx-neg-fail", em)
	}
	if got := len(fake.Requests()); got != 1 {
		t.Errorf("negotiate failure made %d requests, want 1: %+v", got, fake.Requests())
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "" {
		t.Errorf("slot still owned by %q after negotiate failure", user)
	}
	fake.NegotiateCode = 0

	// 成功开始后，槽被占，后来的开始（包括自己的重复）都是 SHARE_BUSY，
	// 而且槽忙先于 offer 形状检查。
	// Once a share is active, later starts — including the sharer's own
	// repeat — answer SHARE_BUSY, and the busy slot is checked before the
	// offer shape.
	fake.ResetRequests()
	writeMsg(t, alice, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("alice share_start got %+v, want share_answer", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	fake.ResetRequests()
	writeMsg(t, bob, shareOfferMsg("tx-bob-busy", shareOfferSDP()))
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeShareBusy || em.TransactionID != "tx-bob-busy" {
		t.Fatalf("bob share_start got %+v, want SHARE_BUSY", em)
	}
	writeMsg(t, alice, shareOfferMsg("tx-alice-busy", shareOfferSDP()))
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeShareBusy || em.TransactionID != "tx-alice-busy" {
		t.Fatalf("alice repeat share_start got %+v, want SHARE_BUSY", em)
	}
	writeMsg(t, bob, shareOfferMsg("tx-bob-bad-busy", "not even sdp"))
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeShareBusy {
		t.Fatalf("malformed share_start while busy got %+v, want SHARE_BUSY", em)
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("busy share_start made %d media requests, want 0: %+v", n, fake.Requests())
	}
}

func TestShareStartAnswerMismatchAndBindFailureRollBackNarrowly(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	// 应答少一条 m-line：协商成功后失败，删这次新建的共享传输并放槽，
	// 会议传输不动，也不做任何绑定。
	// An answer with one m-line missing fails after negotiation: the freshly
	// created share transport is deleted, the slot is released, the meeting
	// transports are untouched, and no bind is attempted.
	fake.ResetRequests()
	fake.DropAnsMLine = true
	writeMsg(t, alice, shareOfferMsg("tx-short-answer", shareOfferSDP()))
	var em protocol.ErrorMessage
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeZLMError || em.TransactionID != "tx-short-answer" {
		t.Fatalf("short answer got %+v, want ZLM_ERROR echoing tx-short-answer", em)
	}
	fake.DropAnsMLine = false
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("short answer made %d requests, want 2 (negotiate + delete): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	fakeplane.AssertRequest(t, reqs[1], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[1].Query; q.Get("id") != "transport-3" || q.Get("token") != "token-3" {
		t.Errorf("delete query = %v, want the share transport-3/token-3", q)
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "" {
		t.Errorf("slot still owned by %q after short answer", user)
	}
	if msgs := collectUntilPong(t, alice, "after-short"); len(msgs) != 0 {
		t.Errorf("alice got extra frames after short-answer error: %s", msgs)
	}

	// 第二个 Member 的绑定失败：已经写进部分传输的共享行必须重绑回空声明，
	// 共享传输删除，槽放回，请求者只收到 ZLM_ERROR。
	// The second Member's bind fails: share rows already written onto some
	// transports are rebound back to empty declarations, the share transport
	// is deleted, the slot is released, and the requester gets only ZLM_ERROR.
	fake.ResetRequests()
	fake.BindFailures = []string{"", "drop"}
	writeMsg(t, alice, shareOfferMsg("tx-bind-fail", shareOfferSDP()))
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeZLMError || em.TransactionID != "tx-bind-fail" {
		t.Fatalf("bind failure got %+v, want ZLM_ERROR echoing tx-bind-fail", em)
	}
	reqs = fake.Requests()
	if len(reqs) != 6 {
		t.Fatalf("bind failure made %d requests, want 6 (negotiate + 2 binds + delete + 2 restore binds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webRoomBinding")
	fakeplane.AssertRequest(t, reqs[3], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[3].Query; q.Get("id") != "transport-4" || q.Get("token") != "token-4" {
		t.Errorf("bind-failure delete query = %v, want share transport-4/token-4", q)
	}
	for i := 4; i < 6; i++ {
		fakeplane.AssertRequest(t, reqs[i], "POST", "/index/api/webRoomBinding")
		var body struct {
			ID    string `json:"id"`
			Seats []struct {
				SeatID string  `json:"seat_id"`
				RTPID  *string `json:"rtp_id"`
				Stream *string `json:"stream"`
			} `json:"seats"`
		}
		if err := json.Unmarshal([]byte(reqs[i].Body), &body); err != nil {
			t.Fatalf("restore bind body %s: %v", reqs[i].Body, err)
		}
		last := body.Seats[len(body.Seats)-1]
		if last.SeatID != "share" || last.RTPID != nil || last.Stream != nil {
			t.Errorf("restore bind %s share row = %+v, want empty declaration", body.ID, last)
		}
		// 其余座位行保持原样：回滚只清共享行。
		// The other seat rows stay intact: rollback only clears the share row.
		if len(body.Seats) != 2 {
			t.Fatalf("restore bind %s has %d rows, want 2 (one Seat + share)", body.ID, len(body.Seats))
		}
		switch body.ID {
		case "transport-1":
			if s := body.Seats[0]; s.SeatID != "2" || s.RTPID == nil || *s.RTPID != "bob" || s.Stream == nil || *s.Stream != "bob" {
				t.Errorf("restore transport-1 seat row = %+v, want bob", s)
			}
		case "transport-2":
			if s := body.Seats[0]; s.SeatID != "1" || s.RTPID == nil || *s.RTPID != "alice" || s.Stream == nil || *s.Stream != "alice" {
				t.Errorf("restore transport-2 seat row = %+v, want alice", s)
			}
		default:
			t.Errorf("unexpected restore transport id %q", body.ID)
		}
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "" {
		t.Errorf("slot still owned by %q after bind failure", user)
	}
	if msgs := collectUntilPong(t, alice, "after-bind-fail"); len(msgs) != 0 {
		t.Errorf("requester alice got extra frames after bind failure error: %s", msgs)
	}
	// 其他 Member 收到空共享的回滚广播，不会残留共享中的视图。
	// The other Member gets the rolled-back update and keeps no stale share.
	if upd := readShareSeatUpdate(t, firstMessage(t, bob)); upd.ShareUserID != "" || upd.ShareResolved {
		t.Errorf("bob rollback seat_update = %+v, want no share", upd)
	}

	// 回滚后槽空闲：一次合规的开始完整成功。
	// After the rollback the slot is free and a conforming start completes.
	fake.BindFailures = nil
	fake.ResetRequests()
	writeMsg(t, alice, shareOfferMsg("tx-good", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-5" {
		t.Fatalf("retry share_start got %+v, want share_answer with transport-5", ans)
	}
}

func TestShareStopDeletesRebindsAndBroadcasts(t *testing.T) {
	fake := fakeplane.New(t)
	_, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	// 没人在共享时停止返回 NOT_SHARING；未入会停止参数错误。
	// Stopping while nobody shares answers NOT_SHARING; unjoined stop is an
	// invalid argument.
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-noshare"})
	var em protocol.ErrorMessage
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeNotSharing || em.TransactionID != "tx-noshare" {
		t.Fatalf("stop with no share got %+v, want NOT_SHARING echoing tx-noshare", em)
	}
	unjoined := dialWS(t, ts)
	writeMsg(t, unjoined, map[string]any{"method": protocol.MethodShareStop})
	readMsg(t, unjoined, &em)
	if em.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("unjoined stop got %+v, want INVALID_ARGUMENT", em)
	}

	writeMsg(t, alice, shareOfferMsg("tx-start", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("share start got %+v, want share_answer", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	// 非共享者停不了别人的共享。
	// A non-sharer cannot stop someone else's share.
	writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-bob-stop"})
	readMsg(t, bob, &em)
	if em.Code != protocol.ErrCodeNotSharing || em.TransactionID != "tx-bob-stop" {
		t.Fatalf("bob stop got %+v, want NOT_SHARING", em)
	}

	// 共享者自己停：删共享传输、全员整表重绑为空共享行、广播 seat_update，
	// 成功没有直接应答帧。
	// The sharer stops: the share transport is deleted, every Member's whole
	// table is rebound with an empty share row, seat_update is broadcast, and
	// success has no direct reply frame.
	fake.ResetRequests()
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-stop"})
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob} {
		raw := firstMessage(t, conn)
		upd := readShareSeatUpdate(t, raw)
		if upd.ShareUserID != "" || upd.ShareResolved {
			t.Errorf("%s stop seat_update share = %q/%v, want empty/false", name, upd.ShareUserID, upd.ShareResolved)
		}
		if strings.Contains(string(raw), `"share_user_id"`) {
			t.Errorf("%s stop seat_update still carries share_user_id: %s", name, raw)
		}
	}
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("stop made %d media requests, want 3 (delete + 2 rebinds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-3" || q.Get("token") != "token-3" {
		t.Errorf("stop delete query = %v, want share transport-3/token-3", q)
	}
	for i := 1; i < 3; i++ {
		fakeplane.AssertRequest(t, reqs[i], "POST", "/index/api/webRoomBinding")
		if !strings.Contains(reqs[i].Body, `"seat_id":"share"`) || strings.Contains(reqs[i].Body, `alice.share`) {
			t.Errorf("stop rebind %s = %s, want share row empty declaration", reqs[i].Body, reqs[i].Body)
		}
	}

	// 再停一次仍是 NOT_SHARING；槽空闲后另一个 Member 可以开始。
	// A repeated stop is NOT_SHARING again; once free another Member can start.
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop, "transaction_id": "tx-stop2"})
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeNotSharing {
		t.Fatalf("repeat stop got %+v, want NOT_SHARING", em)
	}
	writeMsg(t, bob, shareOfferMsg("tx-bob-start", shareOfferSDP()))
	readMsg(t, bob, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-4" {
		t.Fatalf("bob share start got %+v, want share_answer with transport-4", ans)
	}
}

func TestShareHookFlipsOnlyShareResolved(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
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

	// .share 流注册只翻共享就绪标志，不改共享者 Seat 的解析状态。
	// Registering the .share stream flips only the share-ready flag and leaves
	// the sharer's Seat Resolution alone.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice.share"}`)
	if resolved, ok := srv.rooms.MemberResolved("room-a", "alice"); !ok || resolved {
		t.Errorf("alice Seat resolved = %v/%v after .share register, want false/true", resolved, ok)
	}
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob} {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "alice" || !upd.ShareResolved {
			t.Errorf("%s update after .share register = %+v, want alice/true", name, upd)
		}
		for _, s := range upd.Seats {
			if s.SeatID == "1" && s.Resolved {
				t.Errorf("%s row 1 resolved after share register, want unchanged false: %+v", name, s)
			}
		}
	}

	// 重复事件不翻转状态，不广播。
	// A repeated event flips nothing and broadcasts nothing.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice.share"}`)
	if msgs := collectUntilPong(t, bob, "repeat"); len(msgs) != 0 {
		t.Errorf("repeat share register broadcast %s, want nothing", msgs)
	}

	// 不是当前共享者的 .share 事件被忽略。
	// A .share event for someone other than the current sharer is ignored.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"bob.share"}`)
	if msgs := collectUntilPong(t, bob, "wrong-sharer"); len(msgs) != 0 {
		t.Errorf("wrong sharer .share event broadcast %s, want nothing", msgs)
	}
	if _, resolved, _ := srv.rooms.ShareOwner("room-a"); !resolved {
		t.Error("share resolution lost after wrong-sharer event")
	}

	// 注销翻回未就绪并广播。
	// Deregistration flips back to unresolved and broadcasts.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":false,"app":"room-a","stream":"alice.share"}`)
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob} {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "alice" || upd.ShareResolved {
			t.Errorf("%s update after .share deregister = %+v, want alice/false", name, upd)
		}
	}

	// 普通流的注册仍走 Seat 解析，不动共享标志。
	// A regular stream registration still drives Seat Resolution and leaves
	// the share flag alone.
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)
	if resolved, ok := srv.rooms.MemberResolved("room-a", "alice"); !ok || !resolved {
		t.Errorf("alice Seat resolved = %v/%v after regular register, want true/true", resolved, ok)
	}
	if _, resolved, _ := srv.rooms.ShareOwner("room-a"); resolved {
		t.Error("regular stream register flipped share_resolved true")
	}
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob} {
		upd := readShareSeatUpdate(t, firstMessage(t, conn))
		if upd.ShareUserID != "alice" || upd.ShareResolved {
			t.Errorf("%s regular register update = %+v, want share alice/false", name, upd)
		}
	}
}

func TestSharePublishGateHooksAndMainBehaviorUnchanged(t *testing.T) {
	fake := fakeplane.New(t)
	_, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, aliceAcc := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-a")
	collectUntilPong(t, bob, "drain-b")

	writeMsg(t, alice, shareOfferMsg("tx-start", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("share start got %+v, want share_answer", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	// 发布准入：满员房间只有当前共享者的 .share 放行；其他 .share 拒绝。
	// Publish gate: in a full Room only the current sharer's .share is
	// allowed; other .share streams are rejected.
	allowed := postHook(t, ts, "/hook/on_room_join", `{"app":"room-a","stream":"alice.share","ip":"192.0.2.1","port":1}`)
	if hookCode(t, allowed) != 0 {
		t.Errorf("alice.share join hook code = %d, want 0", hookCode(t, allowed))
	}
	for _, stream := range []string{"bob.share", "mallory.share", "mallory"} {
		fields := postHook(t, ts, "/hook/on_room_join", fmt.Sprintf(`{"app":"room-a","stream":%q,"ip":"192.0.2.1","port":1}`, stream))
		if hookCode(t, fields) == 0 {
			t.Errorf("%s join hook allowed, want denied", stream)
		}
	}

	// 共享中 publish_state 与主连接状态不受影响；主连接已协商，重复 offer
	// 仍按原逻辑拒绝为 INVALID_ARGUMENT，不触发任何媒体面调用。
	// publish_state and the meeting connection are unaffected while sharing;
	// the meeting is already negotiated, so a repeat offer is still rejected
	// as INVALID_ARGUMENT without any media-plane call.
	fake.ResetRequests()
	writeMsg(t, alice, map[string]any{
		"method":         protocol.MethodPublishState,
		"audio_muted":    false,
		"video_muted":    false,
		"transaction_id": "tx-state",
	})
	if msgs := collectUntilPong(t, alice, "after-state"); len(msgs) != 0 {
		t.Errorf("publish_state while sharing got %s, want no frames", msgs)
	}
	writeMsg(t, alice, offerMsg("tx-offer-again", testkit.OfferFor(aliceAcc.Layout)))
	var em protocol.ErrorMessage
	readMsg(t, alice, &em)
	if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "tx-offer-again" {
		t.Fatalf("repeat main offer got %+v, want INVALID_ARGUMENT", em)
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("repeat main offer made %d media requests, want 0: %+v", n, fake.Requests())
	}

	// 停止共享后发布准入立即关闭。
	// After stopping, the publish gate closes immediately.
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop})
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))
	fields := postHook(t, ts, "/hook/on_room_join", `{"app":"room-a","stream":"alice.share","ip":"192.0.2.1","port":1}`)
	if hookCode(t, fields) == 0 {
		t.Error("alice.share join hook allowed after stop, want denied")
	}
}

func TestServerRestartClearsShareWithRooms(t *testing.T) {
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
	if ans.Method != protocol.MethodShareAnswer {
		t.Fatalf("alice share_start got %+v, want share_answer", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	// 畸形正文不碰房间与共享。
	// A malformed body touches neither the Room nor its share.
	fields := postHook(t, ts, "/hook/on_server_started", `{not json`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("malformed on_server_started code = %d, want 0", code)
	}
	if user, _, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "alice" {
		t.Fatalf("malformed restart hook changed share owner to %q/%v, want alice/true", user, ok)
	}

	// 真正的重启清掉 Room，共享状态随之消失：没有残留共享者，.share 的
	// 发布准入也随未知房间一起关闭。
	// A real restart clears the Room and the share goes with it: no sharer
	// remains and the .share publish gate closes with the unknown Room.
	fields = postHook(t, ts, "/hook/on_server_started", `{"mediaServerId":"id-1","general.mediaServerId":"id-1"}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_server_started code = %d, want 0", code)
	}
	if _, _, ok := srv.rooms.ShareOwner("room-a"); ok {
		t.Error("share state survived media-plane restart")
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share allowed after media-plane restart, want unknown room rejection")
	}
	if verdict := srv.rooms.PublishGate("room-a", "alice"); verdict == "" {
		t.Error("alice allowed after media-plane restart, want unknown room rejection")
	}
	// 两条入过会的连接先收到 SERVER_RESTARTED，再被服务端关闭。
	// Both joined connections receive SERVER_RESTARTED first and are then closed.
	for _, conn := range []*websocket.Conn{alice, bob} {
		var em protocol.ErrorMessage
		readMsgWithin(t, conn, &em, 2*time.Second)
		if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeServerRestarted {
			t.Fatalf("got %+v, want error SERVER_RESTARTED", em)
		}
	}
}
