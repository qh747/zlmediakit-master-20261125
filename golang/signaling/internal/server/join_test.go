package server

import (
	"fmt"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
	"net/http/httptest"
)

// 入会事务：offer 先对照 Layout 做结构检查，再协商成 answer；每个 Member 的
// 整张 Seat 表都绑定（新来者在内），answer 最后才递出。
// The join transaction: the offer is linted against the Layout first,
// negotiated, every Member's whole Seat table is bound (the newcomer
// included), and only then is the answer delivered.

// answerFor 构造假媒体面要回的 answer SDP：把 Layout 的每条 m-line 方向翻转
// 后照抄，真 answer 照抄 offer 时就是这个做法。
// answerFor builds the answer SDP the fake returns: the Layout's m-lines
// mirrored with the directions flipped, the way a real answer mirrors an
// offer.

func TestOfferNegotiatesBindsAndAnswers(t *testing.T) {
	fake := fakeplane.New(t)
	// 用 Layout 构造一份 answer：这里只核对条数。
	// A Layout-shaped answer: only the count is checked here.
	answer := testkit.AnswerFor(layout.Build(3, 1))
	fake.AnswerSDP = answer
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	// alice 入会并发 offer。
	// alice joins and offers.
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	offerA := testkit.OfferFor(aliceAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-a-offer", offerA))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != protocol.MethodAnswer || aliceAns.TransactionID != "tx-a-offer" {
		t.Fatalf("alice got %+v, want answer echoing tx-a-offer", aliceAns)
	}
	if aliceAns.SDP != answer {
		t.Errorf("answer SDP = %q, want the media plane's SDP unchanged", aliceAns.SDP)
	}
	if aliceAns.TransportID != "transport-1" {
		t.Errorf("transport_id = %q, want transport-1", aliceAns.TransportID)
	}
	// 媒体面的 token 已在协商结果上。answer 必须带上它，Member 才能调
	// webRoomInfo；浏览器可以忽略。
	// The media-plane token is already on the negotiate result. Answer must
	// carry it so a member can call webRoomInfo; the browser may ignore it.
	if aliceAns.Token != "token-1" {
		t.Errorf("token = %q, want the media-plane token token-1", aliceAns.Token)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 (negotiate + bind): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "alice" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=alice", q)
	}
	if fakeplane.TrimForCompare(reqs[0].Body) != fakeplane.TrimForCompare(offerA) {
		t.Errorf("negotiate body = %q, want the offer SDP", reqs[0].Body)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	// alice 坐 Seat 1：她的表是 Seat 2 与 3，都空着，按空声明携带而不是整行
	// 省略；尾部还有一行保留的 share，没有共享时也是空声明。mid 值按座位
	// 顺序连续，所以 Seat 2 占 2,3、Seat 3 占 4,5，Share Slot 占 6,7。
	// alice holds Seat 1: her table is Seats 2 and 3, both vacant, carried
	// as empty declarations rather than skipped; the tail also carries a
	// reserved share row, an empty declaration while no share exists. mid
	// values are contiguous in seat order, so Seat 2 takes 2,3, Seat 3 takes
	// 4,5, and the Share Slot takes 6,7.
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)

	// bob 入会并发 offer：现在每个 Member 的表都被绑定，新来者也在内。
	// bob joins and offers: now every Member's table is bound, the newcomer
	// included.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-b", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	offerB := testkit.OfferFor(bobAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, bob, offerMsg("tx-b-offer", offerB))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer || bobAns.SDP != answer || bobAns.TransportID != "transport-2" {
		t.Fatalf("bob got %+v, want answer with the media plane SDP and transport-2", bobAns)
	}

	reqs = fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (negotiate + 2 binds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "bob" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=bob", q)
	}
	// 先是新来者自己的表：除自己座位外的每个 Seat，stream 就是 user_id，
	// 空座位给空声明。
	// The newcomer's own table first: every Seat but their own, stream ==
	// user_id, vacant Seats as empty declarations.
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"alice","stream":"alice"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	// 然后是既有 Member 的整张表，走他自己的传输。
	// Then the existing Member's whole table on their own transport.
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webRoomBinding")
	fakeplane.BodyIsJSON(t, reqs[2], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
}

func TestJoinCompletesWithUnresolvedBinds(t *testing.T) {
	// 每个回显 Seat 都是 resolved=false——有据可查的迟到发布者状态。入会
	// 仍必须完成并递出 answer。
	// Every echoed Seat is resolved=false — the documented late-publisher
	// state. The join must complete and deliver the answer anyway.
	fake := fakeplane.New(t)
	fake.AnswerSDP = testkit.AnswerFor(layout.Build(2, 1))
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

	writeMsg(t, conn, offerMsg("tx", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("got %+v, want answer despite unresolved binds", ans)
	}
}

// 结构检查契约：结构不对的 offer 按 BAD_LAYOUT 或 BAD_DIRECTION 拒绝，媒体
// 面 ZERO 请求——不会先建出一条还要再删的传输。Member 保持已入会，可以带
// 改好的 offer 重试。
// The lint contract: a structurally wrong offer is rejected as BAD_LAYOUT or
// BAD_DIRECTION and the media plane receives ZERO requests — no transport is
// created that would then need deleting. The Member stays joined and may
// retry with a corrected offer.

func TestOfferLintRejectsWithoutTouchingMediaPlane(t *testing.T) {
	fake := fakeplane.New(t)
	fake.AnswerSDP = testkit.AnswerFor(layout.Build(3, 1))
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	offer := testkit.OfferFor(acc.Layout)
	sections := testkit.SectionsOf(offer)

	unknownMid := func(in []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), in...)
		out[len(out)-1].Mid = "99"
		return out
	}
	wrongDirection := func(in []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), in...)
		// Uplink 本该是 sendonly。
		// uplink must be sendonly.
		out[0].Direction = layout.DirectionRecvonly
		return out
	}

	cases := []struct {
		name   string
		code   string
		mutate func([]testkit.Section) []testkit.Section
	}{
		{name: "m-line count differs", code: protocol.ErrCodeBadLayout, mutate: testkit.DropLast},
		{name: "mid set differs", code: protocol.ErrCodeBadLayout, mutate: unknownMid},
		{name: "direction differs", code: protocol.ErrCodeBadDirection, mutate: wrongDirection},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.ResetRequests()
			writeMsg(t, conn, offerMsg("tx-bad", testkit.MakeSDP(c.mutate(sections))))
			var em protocol.ErrorMessage
			readMsg(t, conn, &em)
			if em.Method != protocol.MethodError || em.Code != c.code {
				t.Fatalf("got %+v, want error %s", em, c.code)
			}
			if em.TransactionID != "tx-bad" {
				t.Errorf("transaction_id = %q, want tx-bad", em.TransactionID)
			}
			if n := len(fake.Requests()); n != 0 {
				t.Fatalf("media plane got %d requests, want 0: %+v", n, fake.Requests())
			}
		})
	}

	// 被拒的 offer 什么也没改：Member 仍处于已入会，一份合规的 offer 走完整个
	// 事务。
	// The rejected offers changed nothing: the Member is still joined and a
	// conforming offer completes the transaction.
	fake.ResetRequests()
	writeMsg(t, conn, offerMsg("tx-ok", offer))
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("got %+v, want answer after a corrected offer", ans)
	}
	if len(fake.Requests()) == 0 {
		t.Fatal("a corrected offer produced no media-plane requests")
	}
}

// 窄回滚契约：真正的媒体面失败——调用本身失败、非 200 状态、绑定体里未知或
// 重复的 mid、hook 拒绝以错误浮出、或 answer 少了一条 m-line——把入会整个回
// 滚。新来者的传输被删，媒体面与 Room 都不留半途而废的东西，客户端收到
// ZLM_ERROR。每次失败都还原出同一份入会前快照（幂等），释放的座位下次入会
// 照常分配。
// The narrow rollback contract: a real media-plane failure — the call
// failing, a non-200 status, an unknown or duplicated mid in the bind body,
// a hook denial surfaced as an error, or an answer that dropped an m-line —
// rolls the join back. The newcomer's transport is deleted, nothing
// half-applied is left on the media plane or in the Room, and the client is
// rejected with ZLM_ERROR. Every failing attempt restores exactly the same
// pre-join snapshot (idempotent), and the released Seat is handed out again
// on the next join.

func TestOfferRollbackMatrix(t *testing.T) {
	cases := []struct {
		name string
		// 每次尝试、每次 bind 调用依次消耗的失败形态。
		// bind failure modes consumed per bind call, per attempt.
		fail         []string
		dropAnsMLine bool
	}{
		{name: "transport failure on the newcomer's own bind", fail: []string{"drop"}},
		{name: "transport failure on an existing Member's bind", fail: []string{"", "drop"}},
		{name: "non-200 status on an existing Member's bind", fail: []string{"", "status"}},
		{name: "unknown mid in the bind response body", fail: []string{"", "unknown_mid"}},
		{name: "duplicate mid in the bind response body", fail: []string{"", "duplicate_mid"}},
		{name: "Incorrect secret surfaced as a bind error", fail: []string{"", "unauthorized"}},
		{name: "answer dropped an m-line (codec mismatch)", dropAnsMLine: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake, ts := roomWithAlice(t)

			// 两次一模一样的失败尝试：无论上一次留下什么，每次都必须还原出同
			// 一份入会前快照。
			// Two identical failing attempts: each must restore the same
			// pre-join snapshot, whatever the previous one left behind.
			var lastRestore string
			for attempt := 1; attempt <= 2; attempt++ {
				bob := dialWS(t, ts)
				writeMsg(t, bob, joinMsg("", "room-a", "bob"))
				var bobAcc protocol.JoinAccept
				readMsg(t, bob, &bobAcc)

				fake.ResetRequests()
				fake.BindFailures = append(fake.BindFailures, c.fail...)
				fake.DropAnsMLine = c.dropAnsMLine
				txn := fmt.Sprintf("tx-bad-%d", attempt)
				writeMsg(t, bob, offerMsg(txn, testkit.OfferFor(bobAcc.Layout)))
				var em protocol.ErrorMessage
				readMsg(t, bob, &em)
				if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeZLMError {
					t.Fatalf("attempt %d: got %+v, want error %s", attempt, em, protocol.ErrCodeZLMError)
				}
				if em.TransactionID != txn {
					t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
				}
				if em.Reason == "" {
					t.Errorf("attempt %d: ZLM_ERROR carries no reason", attempt)
				}

				reqs := fake.Requests()
				if len(reqs) == 0 {
					t.Fatal("a failed join produced no media-plane requests")
				}
				// 第一条是 negotiate。
				// negotiate.
				fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")

				// 回滚前尝试过的绑定，加上其后跟随的还原推送。新来者自己的
				// 绑定失败碰不到任何既有 Member，没有可重推的东西；既有
				// Member 的表一旦发出去，他的入会前表就会盖过已生效的部
				// 分重推一次。
				// The binds attempted before the rollback, and the restore
				// pushes that follow it. The newcomer's own failing bind
				// touches no existing Member, so there is nothing to
				// re-push; once an existing Member's table went out, their
				// pre-join table is re-pushed over whatever stuck.
				wantBinds := len(c.fail)
				wantRestores := 0
				if len(c.fail) > 1 {
					wantRestores = 1
				}
				if c.dropAnsMLine {
					wantBinds, wantRestores = 0, 0
				}
				binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
				if len(binds) != wantBinds+wantRestores {
					t.Fatalf("attempt %d: media plane got %d binds, want %d (%d attempted + %d restored): %+v",
						attempt, len(binds), wantBinds+wantRestores, wantBinds, wantRestores, binds)
				}

				// 回滚删掉了新来者的传输——除它之外谁也没删。
				// The rollback deleted the newcomer's transport — and
				// nothing else did.
				deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
				if len(deletes) != 1 {
					t.Fatalf("attempt %d: got %d deletes, want exactly 1: %+v", attempt, len(deletes), deletes)
				}
				if q := deletes[0].Query; q.Get("id") != fmt.Sprintf("transport-%d", attempt+1) ||
					q.Get("token") != fmt.Sprintf("token-%d", attempt+1) {
					t.Errorf("delete query = %v, want the newcomer's transport-%d/token-%d",
						q, attempt+1, attempt+1)
				}

				if wantRestores > 0 {
					// 还原是最后一条 bind，带的是入会前的表：新来者的座位重新
					// 空置，按空声明携带而不是整行省略。
					// The restore is the last bind and carries the pre-join
					// table: the newcomer's Seat vacant again, as an empty
					// declaration, not skipped.
					restore := binds[len(binds)-1]
					fakeplane.BodyIsJSON(t, restore, `{"id":"transport-1","seats":[
						{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
						{"seat_id":"share","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
					]}`)
					if attempt > 1 && restore.Body != lastRestore {
						t.Errorf("attempt %d: restore body = %s, want the identical pre-join snapshot %s",
							attempt, restore.Body, lastRestore)
					}
					lastRestore = restore.Body
				}
			}

			// 幂等得证、状态完全释放：同一个座位再次分配出去，一份干净的
			// offer 走完整个事务，既有 Member 的表带着回到座位上的新来者重新
			// 绑定。
			// Idempotence proven and the state fully released: the same Seat
			// is handed out again and a clean offer completes the whole
			// transaction, re-binding the existing Member's table with the
			// newcomer back on their Seat.
			bob := dialWS(t, ts)
			writeMsg(t, bob, joinMsg("", "room-a", "bob"))
			var bobAcc protocol.JoinAccept
			readMsg(t, bob, &bobAcc)

			fake.ResetRequests()
			fake.DropAnsMLine = false
			writeMsg(t, bob, offerMsg("tx-good", testkit.OfferFor(bobAcc.Layout)))
			var ans protocol.Answer
			readMsg(t, bob, &ans)
			if ans.Method != protocol.MethodAnswer {
				t.Fatalf("after rollback: got %+v, want answer on retry", ans)
			}
			binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webRoomBinding")
			fakeplane.BodyIsJSON(t, binds[len(binds)-1], `{"id":"transport-1","seats":[
				{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
				{"seat_id":"share","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
			]}`)
		})
	}
}

// roomWithAlice 起一个两座房间：alice 已入会、已在 transport-1 上协商、她的
// 表已绑定一次。回滚测试拿它当靶子跑 bob 的失败入会。
// roomWithAlice starts a two-seat room with alice joined and negotiated on
// transport-1, her table bound once. The rollback tests drive bob's failed
// join attempts against it.
func roomWithAlice(t *testing.T) (*fakeplane.Plane, *httptest.Server) {
	t.Helper()
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	writeMsg(t, alice, offerMsg("tx-a", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodAnswer || ans.TransportID != "transport-1" {
		t.Fatalf("alice got %+v, want answer with transport-1", ans)
	}
	return fake, ts
}

// filterMethodPath 按方法与路径过滤已记录的请求，保持到达顺序。
// filterMethodPath returns the recorded requests matching method and path, in
// arrival order.
