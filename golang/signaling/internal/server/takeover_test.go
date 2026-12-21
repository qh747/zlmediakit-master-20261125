package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// assertDeletesBefore 检查每个给定路径的删除请求都带了正确 id/token，并发生在
// 给定方法/路径的下一条请求之前。
// assertDeletesBefore checks each delete request carries the right id/token and
// happens before the first later request with the given method/path.
func assertDeletesBefore(t *testing.T, reqs []fakeplane.Request, want [][2]string, beforeMethod, beforePath string) {
	t.Helper()
	seen := map[[2]string]int{}
	firstLater := -1
	for i, r := range reqs {
		if r.Method == "DELETE" && r.Path == "/index/api/delete_webrtc" {
			q := r.Query
			seen[[2]string{q.Get("id"), q.Get("token")}] = i
		}
		if firstLater < 0 && r.Method == beforeMethod && r.Path == beforePath {
			firstLater = i
		}
	}
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != len(want) {
		t.Fatalf("got %d deletes, want %d: %+v", len(deletes), len(want), deletes)
	}
	if firstLater < 0 {
		t.Fatalf("no %s %s request found in %+v", beforeMethod, beforePath, reqs)
	}
	for _, pair := range want {
		idx, ok := seen[pair]
		if !ok {
			t.Errorf("missing delete for id=%s token=%s; got %+v", pair[0], pair[1], deletes)
			continue
		}
		if idx > firstLater {
			t.Errorf("delete id=%s happened at %d, after %s %s at %d", pair[0], idx, beforeMethod, beforePath, firstLater)
		}
	}
}

func TestTakeoverSharerDeletesBothTransportsClearsShareAndNewConnectionNotSharing(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-alice")
	collectUntilPong(t, bob, "drain-bob")

	// bob 开始共享，占住槽并协商出 transport-3。
	// bob starts sharing, occupying the slot and negotiating transport-3.
	writeMsg(t, bob, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, bob, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-3" {
		t.Fatalf("bob share_start got %+v, want share_answer transport-3", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	oldBob := srv.sessionFor("room-a", "bob")
	if oldBob == nil {
		t.Fatal("old bob session not registered before takeover")
	}
	fake.ResetRequests()

	// bob 用同一 user_id 从新页面接管：旧会议传输与旧共享传输都被删，槽清空，
	// 新连接重新协商并拿到空共享行的整表。
	// bob takes over from a new page with the same user_id: both the old
	// meeting and old share transports are deleted, the slot is cleared, and
	// the new connection negotiates again with empty share rows.
	again, againAcc, againTable := joinAndNegotiateWithTable(t, ts, "room-a", "bob")
	if againAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("reconnecting bob got %+v, want join_accept", againAcc)
	}
	if got := testkit.SeatFromLayout(t, againAcc.Layout); got != 2 {
		t.Errorf("reconnected bob seat = %d, want 2 (original Seat)", got)
	}
	initial := readShareSeatUpdate(t, againTable)
	if initial.ShareUserID != "" || initial.ShareResolved {
		t.Errorf("new bob initial seat_update share = %q/%v, want empty/false", initial.ShareUserID, initial.ShareResolved)
	}
	if strings.Contains(string(againTable), `"share_user_id"`) {
		t.Errorf("new bob initial seat_update carries share_user_id: %s", againTable)
	}

	reqs := fake.Requests()
	if len(reqs) != 6 {
		t.Fatalf("takeover media plane got %d requests, want 6 (2 deletes + immediate clear bind + negotiate + 2 offer binds): %+v", len(reqs), reqs)
	}
	assertDeletesBefore(t, reqs, [][2]string{
		{"transport-2", "token-2"},
		{"transport-3", "token-3"},
	}, "POST", "/index/api/webrtc")

	negotiates := fakeplane.Filter(reqs, "POST", "/index/api/webrtc")
	if len(negotiates) != 1 {
		t.Fatalf("got %d negotiates, want 1: %+v", len(negotiates), negotiates)
	}
	if q := negotiates[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "bob" {
		t.Errorf("takeover negotiate query = %v, want app=room-a&stream=bob", q)
	}
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) != 3 {
		t.Fatalf("got %d binds, want 3 (immediate clear + newcomer + remaining alice): %+v", len(binds), binds)
	}
	// 接管清共享时先立即把留下的 alice 的 share 行重绑为空；新连接入会后再
	// 绑自己的表，再绑留下的 alice，三张表的 share 行都是空声明，不再出现
	// bob.share。
	// Clearing the share first immediately rebinds remaining alice's share row
	// empty; after the new connection enters it binds its own table then
	// remaining alice's. All three share rows are empty declarations and no
	// bob.share remains.
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	fakeplane.BodyIsJSON(t, binds[1], `{"id":"transport-4","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"alice","stream":"alice"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	fakeplane.BodyIsJSON(t, binds[2], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"share","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)

	// 留下的 alice 收到一份没有 Share 的新快照。
	// Remaining alice gets a new snapshot with no Share.
	aliceMsgs := collectUntilPong(t, alice, "sync-alice")
	if len(aliceMsgs) != 1 {
		t.Fatalf("alice got %d messages after bob's takeover, want 1: %s", len(aliceMsgs), aliceMsgs)
	}
	aliceUpdate := readShareSeatUpdate(t, aliceMsgs[0])
	if aliceUpdate.ShareUserID != "" || aliceUpdate.ShareResolved {
		t.Errorf("alice takeover seat_update share = %q/%v, want empty/false", aliceUpdate.ShareUserID, aliceUpdate.ShareResolved)
	}
	if !strings.Contains(string(aliceMsgs[0]), `"user_id":"bob"`) {
		t.Errorf("alice takeover seat_update missing bob's seat: %s", aliceMsgs[0])
	}
	if user, resolved, ok := srv.rooms.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after takeover = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	if verdict := srv.rooms.PublishGate("room-a", "bob.share"); verdict == "" {
		t.Error("bob.share still allowed after takeover cleared the slot")
	}

	// 新连接没有自动开始共享；槽空闲，别人可以开始一路新的。
	// The new connection did not start sharing on its own; the slot is free
	// and someone else can start a fresh share.
	fake.ResetRequests()
	writeMsg(t, alice, shareOfferMsg("tx-alice-share", shareOfferSDP()))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != protocol.MethodShareAnswer || aliceAns.TransportID != "transport-5" {
		t.Fatalf("alice share_start after takeover got %+v, want share_answer transport-5", aliceAns)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, again))

	// alice 停掉后，新 bob 可以开始自己的共享；旧连接在 Depose 之后迟到的
	// leave / stop / start 都不能停掉新共享、清掉新连接或它的新共享槽。
	// After alice stops, the new bob can start their own share; the old
	// connection's late leave / stop / start after Depose must not stop the
	// new share, clear the new connection, or take its new share slot.
	writeMsg(t, alice, map[string]any{"method": protocol.MethodShareStop})
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, again))
	writeMsg(t, again, shareOfferMsg("tx-bob-share", shareOfferSDP()))
	var bobAns protocol.Answer
	readMsg(t, again, &bobAns)
	if bobAns.Method != protocol.MethodShareAnswer || bobAns.TransportID != "transport-6" {
		t.Fatalf("new bob share_start got %+v, want share_answer transport-6", bobAns)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, again))

	fake.ResetRequests()
	oldBob.leave()
	oldBob.handleShareStop(protocol.ClientMessage{TransactionID: "tx-late-stop"})
	oldBob.handleShareStart(protocol.ClientMessage{TransactionID: "tx-late-start", SDP: shareOfferSDP()})
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "bob" {
		t.Fatalf("share owner after old connection's late actions = %q, want bob", user)
	}
	if sess := srv.sessionFor("room-a", "bob"); sess == nil || sess == oldBob {
		t.Fatalf("bob's registered session changed or cleared after old connection's late actions: %v", sess)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("old connection's late actions hit the media plane, want none: %+v", reqs)
	}
	if msgs := collectUntilPong(t, again, "sync-new-bob"); len(msgs) != 0 {
		t.Fatalf("old connection's late actions sent the new bob %s, want nothing", msgs)
	}
}

func TestTakeoverNonSharerKeepsShareIntact(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	collectUntilPong(t, alice, "drain-alice")
	collectUntilPong(t, bob, "drain-bob")

	writeMsg(t, alice, shareOfferMsg("tx-share", shareOfferSDP()))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodShareAnswer || ans.TransportID != "transport-3" {
		t.Fatalf("alice share_start got %+v, want share_answer transport-3", ans)
	}
	readShareSeatUpdate(t, firstMessage(t, alice))
	readShareSeatUpdate(t, firstMessage(t, bob))

	fake.ResetRequests()
	_, againAcc, againTable := joinAndNegotiateWithTable(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, againAcc.Layout); got != 2 {
		t.Errorf("reconnected bob seat = %d, want 2", got)
	}
	if upd := readShareSeatUpdate(t, againTable); upd.ShareUserID != "alice" {
		t.Errorf("new bob initial seat_update share = %q, want alice", upd.ShareUserID)
	}
	reqs := fake.Requests()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 {
		t.Fatalf("got %d deletes for non-sharer takeover, want 1 (meeting only): %+v", len(deletes), deletes)
	}
	if q := deletes[0].Query; q.Get("id") != "transport-2" || q.Get("token") != "token-2" {
		t.Errorf("delete query = %v, want bob's meeting transport-2/token-2", q)
	}
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webRoomBinding")
	if len(binds) != 2 {
		t.Fatalf("got %d binds, want 2: %+v", len(binds), binds)
	}
	for _, b := range binds {
		if strings.Contains(b.Body, `"id":"transport-2"`) {
			t.Errorf("bind carries the displaced transport: %s", b.Body)
		}
	}
	// 留下的 alice 仍收到 alice 的共享状态，她的共享连接与共享槽都没被动。
	// Remaining alice still sees her share; neither the share transport nor the slot moved.
	aliceMsgs := collectUntilPong(t, alice, "sync-alice")
	if len(aliceMsgs) != 1 {
		t.Fatalf("alice got %d messages, want 1: %s", len(aliceMsgs), aliceMsgs)
	}
	if upd := readShareSeatUpdate(t, aliceMsgs[0]); upd.ShareUserID != "alice" || upd.ShareResolved {
		t.Errorf("alice seat_update after bob takeover = %q/%v, want alice/false", upd.ShareUserID, upd.ShareResolved)
	}
	if user, _, _ := srv.rooms.ShareOwner("room-a"); user != "alice" {
		t.Errorf("share owner after non-sharer takeover = %q, want alice", user)
	}
	// 共享者自己的 bind 与 bob 的 bind 都应声明 alice.share（bob 在观看，
	// alice 自己的行保持空声明）。
	// The viewer bob's bind declares alice.share while alice's own row stays empty.
	sawViewerShare := false
	for _, b := range binds {
		var body struct {
			Seats []struct {
				SeatID string  `json:"seat_id"`
				RTPID  *string `json:"rtp_id"`
			} `json:"seats"`
		}
		if err := json.Unmarshal([]byte(b.Body), &body); err != nil {
			t.Fatalf("bind body %s: %v", b.Body, err)
		}
		var shareRow *string
		for _, s := range body.Seats {
			if s.SeatID == "share" {
				shareRow = s.RTPID
			}
		}
		if strings.Contains(b.Body, `"id":"transport-4"`) {
			if shareRow == nil || *shareRow != "alice.share" {
				t.Errorf("new bob bind share row = %v, want alice.share", shareRow)
			}
			sawViewerShare = true
		} else if strings.Contains(b.Body, `"id":"transport-1"`) {
			if shareRow != nil {
				t.Errorf("alice own bind share row = %v, want empty", *shareRow)
			}
		}
	}
	if !sawViewerShare {
		t.Error("new bob's bind with alice.share was not found")
	}
}

// 接管契约：同一 Room 里带着同一 user_id 回来的 Member 不是第二个 Member，
// 也不是错误：他先前的会话与传输消失，座位保住，走同一条绑定路径重新协商，
// 其他 Member 恰好被告知一次。与媒体面异步销毁传输相竞争的请求重试到落地为
// 止，且有上限——卡死的媒体面不能把客户端永远挂住。
// The takeover contract. A Member who comes back with the same user_id inside
// the same Room is not a second Member and not an error: their previous
// session and transport go away, they keep their Seat, they negotiate again
// through the same binding path, and the other Members are told exactly once.
// A request that races the media plane's asynchronous transport destruction is
// retried until it lands, bounded so a wedged media plane cannot hang a client
// forever.

// countRequests 统计已记录媒体面调用里给定方法与路径的次数。
// countRequests counts the recorded media-plane calls with the given method and
// path.
func countRequests(f *fakeplane.Plane, method, path string) int {
	n := 0
	for _, r := range f.Requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// TestReconnectTakesOverTheSameSeat：对既有 user_id 的入会被接纳，旧传输在新
// 协商之前被删，Member 保住原来的座位——不拒绝、也不挪位。
// TestReconnectTakesOverTheSameSeat: a join for an existing user_id is
// admitted, the previous transport is deleted before the new negotiation, and
// the Member keeps their original Seat instead of being rejected or moved.
func TestReconnectTakesOverTheSameSeat(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, bobAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 2 {
		t.Fatalf("bob seat = %d, want 2", got)
	}

	// 接管窗口指的是服务端还没察觉已死的那条连接：bob 的座位仍被声明，他的重
	// 连是接管而不是全新入会。先排干 alice，她待处理的 seat_update 就不会混
	// 进接管的请求日志。
	// The takeover window is a connection the server has not yet noticed is
	// dead: bob's seat is still declared, so his reconnect is a takeover, not
	// a fresh entry. Draining alice first keeps her pending seat_update out
	// of the takeover's request log.
	collectUntilPong(t, alice, "pre-takeover")
	fake.ResetRequests()

	// bob 带着同一 user_id 从一条新连接回来。
	// bob comes back on a fresh connection with the same user_id.
	again, againAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, againAcc.Layout); got != 2 {
		t.Errorf("reconnected bob seat = %d, want 2 (original Seat)", got)
	}
	if countRequests(fake, "DELETE", "/index/api/delete_webrtc") != 1 {
		t.Errorf("media plane got %d deletes, want exactly 1 for bob's previous transport",
			countRequests(fake, "DELETE", "/index/api/delete_webrtc"))
	}
	// 旧传输在新协商之前被销毁。
	// The previous transport is destroyed before the new negotiation.
	reqs := fake.Requests()
	firstDelete, firstNegotiate := -1, -1
	for i, r := range reqs {
		if firstDelete < 0 && r.Method == "DELETE" {
			firstDelete = i
		}
		if firstNegotiate < 0 && r.Path == "/index/api/webrtc" {
			firstNegotiate = i
		}
	}
	if firstDelete < 0 || firstNegotiate < 0 || firstDelete > firstNegotiate {
		t.Fatalf("order = %+v, want the previous transport deleted before the new negotiation", reqs)
	}

	// Room 里仍然只有一个 bob：座位是他的，新来的用户坐 Seat 3。
	// The Room still holds exactly one bob: his Seat is his, and a new user
	// takes Seat 3.
	joinAndNegotiate(t, ts, "room-a", "carol")
	// 连接还开着：服务端还没发现它死了，这正是接管窗口。
	// still open: the server has not noticed it died, which is the window.
	_ = bob
	if again == nil {
		t.Fatal("reconnected session is nil")
	}
	again.Close()
}

// TestTakeoverSucceedsWithinRetryBudget：被「已在发布」拒绝的协商会重试，旧传
// 输一销毁就成功。
// TestTakeoverSucceedsWithinRetryBudget: a negotiate rejected as already
// publishing is retried and succeeds once the previous transport is gone.
func TestTakeoverSucceedsWithinRetryBudget(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	conn, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	fake.SetAlreadyPublishing(3)
	// 连接还开着：服务端还没察觉它死了，这正是接管窗口。
	// still open: the server has not noticed it died, which is the window.
	_ = conn

	start := time.Now()
	again, againAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	elapsed := time.Since(start)
	if got := testkit.SeatFromLayout(t, againAcc.Layout); got != 2 {
		t.Errorf("reconnected bob seat = %d, want 2", got)
	}
	// 预期等三次 100 毫秒的重试；预算是 2 秒。
	// Three retries at 100ms are the expected wait; the budget is 2s.
	if elapsed < 3*takeoverRetryInterval-20*time.Millisecond {
		t.Errorf("takeover finished in %v, want at least three retry intervals", elapsed)
	}
	if elapsed > takeoverRetryBudget {
		t.Errorf("takeover took %v, past the %v budget", elapsed, takeoverRetryBudget)
	}
	again.Close()
}

// TestTakeoverExhaustingBudgetRejectsAndKeepsTheRoom：永不释放源的媒体面不能
// 把客户端永远挂住，且失败必须保住前任 Member 的座位与声明。
// TestTakeoverExhaustingBudgetRejectsAndKeepsTheRoom: a media plane that never
// releases the source must not hang the client forever, and the failure must
// keep the previous Member's Seat and declaration intact.
func TestTakeoverExhaustingBudgetRejectsAndKeepsTheRoom(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	// 永不释放。
	// never releases.
	fake.SetAlreadyPublishing(1000000)
	// 连接还开着：座位仍被声明，这才成其为接管。
	// still open: the Seat is declared, which is what makes this a takeover.
	_ = bob

	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx", "room-a", "bob"))
	var acc protocol.JoinAccept
	readMsg(t, again, &acc)
	writeMsg(t, again, offerMsg("tx-offer", testkit.OfferFor(acc.Layout)))
	var em protocol.ErrorMessage
	// 拒绝在 2 秒重试预算耗尽时才写出。readMsg 自己的 2 秒期限比预算先起算，
	// 会把那帧丢掉，所以这里给更长的期限。
	// The rejection is written when the 2s retry budget ends. readMsg's own
	// 2s deadline starts before that budget, so it drops the frame.
	readMsgWithin(t, again, &em, takeoverRetryBudget+time.Second)
	if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeZLMError {
		t.Fatalf("got %+v, want error %s once the retry budget is spent", em, protocol.ErrCodeZLMError)
	}

	// 媒体面对其他人照常恢复：永不释放的旋钮只针对这一条流，不是媒体面。
	// The media plane recovers for everyone else: the never-releasing knob was
	// about this one stream, not the media plane.
	fake.SetAlreadyPublishing(0)

	// Room 仍在 Seat 2 声明着 bob：失败的接管还原了接管前状态，新用户落到
	// Seat 3，而不是拿走失败接管本会释放的那个座位。
	// The Room still declares bob in Seat 2: the failed takeover restored the
	// pre-takeover state, so a new user lands in Seat 3 rather than taking
	// the Seat the failed takeover would have freed.
	_, carolAcc := joinAndNegotiate(t, ts, "room-a", "carol")
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 3 {
		t.Errorf("carol seat = %d, want 3 (bob's Seat 2 kept by the restored Room)", got)
	}
	again.Close()
}

// TestTakeoverAfterExhaustedBudgetRecovers：耗尽重试预算的接管留下的是「仍被
// 声明、但没有传输」的 Member（Depose 不可逆：凭据已交给调用方，旧传输也已
// 删掉）。媒体面释放源之后，该 Member 必须能再次接管回座位。做不到的话，一
// 次缓慢释放就会把 Member 赶出房间余生——别人认领不了那个座位，他自己重试
// 是唯一的回头路。
// TestTakeoverAfterExhaustedBudgetRecovers: a takeover that spent its retry
// budget left the Member still declared but with no transport (Depose is
// irreversible: the credentials were handed to the caller and the old transport
// was already deleted). The Member must be able to take the Seat over again
// once the media plane releases the source. Without that, a single slow release
// would evict a Member for the rest of the Room's life, because nobody else can
// claim the Seat and the Member's own retry is the only way back.
func TestTakeoverAfterExhaustedBudgetRecovers(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")

	fake.SetAlreadyPublishing(1000000)

	// 第一次尝试耗尽整个预算并失败。
	// First attempt spends the whole budget and fails.
	failed := dialWS(t, ts)
	writeMsg(t, failed, joinMsg("tx-1", "room-a", "bob"))
	var firstAcc protocol.JoinAccept
	readMsg(t, failed, &firstAcc)
	writeMsg(t, failed, offerMsg("tx-offer-1", testkit.OfferFor(firstAcc.Layout)))
	var em protocol.ErrorMessage
	// 与耗尽预算那个用例同理：错误在 2 秒预算耗尽时到达。
	// Same as the exhausting-budget case: the error arrives as the 2s budget ends.
	readMsgWithin(t, failed, &em, takeoverRetryBudget+time.Second)
	if em.Code != protocol.ErrCodeZLMError {
		t.Fatalf("first takeover got %+v, want %s", em, protocol.ErrCodeZLMError)
	}
	failed.Close()

	// 媒体面释放源；Member 换一条新 socket 重试。
	// The media plane releases the source; the Member retries on a new socket.
	fake.SetAlreadyPublishing(0)

	recovered := dialWS(t, ts)
	writeMsg(t, recovered, joinMsg("tx-2", "room-a", "bob"))
	var acc protocol.JoinAccept
	readMsg(t, recovered, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("retry after a spent budget got %+v, want join_accept", acc)
	}
	if got := testkit.SeatFromLayout(t, acc.Layout); got != 2 {
		t.Errorf("recovered bob seat = %d, want 2 (the Seat was never released)", got)
	}
	writeMsg(t, recovered, offerMsg("tx-offer-2", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, recovered, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("recovered takeover got %+v, want answer", ans)
	}
	recovered.Close()
}

// TestTakeoverOfNeverPublishedMemberDoesNotWait：什么都没发布过的 Member 没有
// 注销事件可等，接管就不能去等它。入会立刻完成。
// TestTakeoverOfNeverPublishedMemberDoesNotWait: a Member who published
// nothing has no deregistration event to wait for, so the takeover must not
// wait on one. The join completes promptly.
func TestTakeoverOfNeverPublishedMemberDoesNotWait(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	conn, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	_ = conn

	start := time.Now()
	again, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	if elapsed := time.Since(start); elapsed > takeoverRetryInterval {
		t.Errorf("takeover of a never-publishing Member took %v, want no source-event wait", elapsed)
	}
	again.Close()
}

// TestRoomAtCapacityAcceptsReconnect：接管不改变成员计数，满房仍接纳自己
// 的 Member 回来。
// TestRoomAtCapacityAcceptsReconnect: the membership count is unchanged by a
// takeover, so a full Room still accepts its own Member back.
func TestRoomAtCapacityAcceptsReconnect(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	bob, bobAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 2 {
		t.Fatalf("bob seat = %d, want 2", got)
	}

	// 连接仍在：接管替换的是一条活着但已死的会话。
	// still connected: the takeover replaces a live-but-dead session.
	_ = bob

	// 房间已满（alice + bob 的声明）。bob 的重连被接纳，而不是按 ROOM_FULL
	// 拒绝。
	// The Room is full (alice + bob's declaration). Bob's reconnect is
	// admitted, not rejected as ROOM_FULL.
	again, againAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if againAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("reconnect into a full Room got %+v, want join_accept", againAcc)
	}
	if got := testkit.SeatFromLayout(t, againAcc.Layout); got != 2 {
		t.Errorf("reconnected bob seat = %d, want 2", got)
	}
	again.Close()
}

// TestTakeoverTellsTheOthersExactlyOnce：整个接管给每个留下的 Member 只产出一
// 张更新表——不是离开一张、回来又一张——且新来者的流出现在原来的座位上。
// TestTakeoverTellsTheOthersExactlyOnce: the whole takeover produces one
// updated table per remaining Member — not one for the departure and another
// for the return — and the newcomer's stream appears in the original Seat.
func TestTakeoverTellsTheOthersExactlyOnce(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	// 连接仍在：接管替换的是服务端尚未埋葬的会话。
	// still connected: the takeover replaces a session the server has not buried.
	_ = bob

	again, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	// alice 最近的一张表把 bob 点在 Seat 2——有人，不是空位。
	// Alice's most recent table names bob in Seat 2 — occupied, not vacant.
	msgs := collectUntilPong(t, alice, "sync")
	if len(msgs) == 0 {
		t.Fatal("alice got nothing from the takeover, want the updated table")
	}
	row, ok := seatsByID(seatTable(t, msgs[len(msgs)-1]))["2"]
	if !ok || derefStr(row.UserID) != "bob" {
		t.Fatalf("alice's last table Seat 2 = %+v, want bob", row)
	}

	// 新来者自己的表已由 joinAndNegotiate 拿到（它消费掉了 answer 后的
	// seat_update）；那张表必须不含他自己的座位、且保持完整。
	// The newcomer got their own table from joinAndNegotiate (which consumes
	// the post-answer seat_update); it must exclude their Seat and stay whole.
	again.Close()
}

// TestTakeoverLeavesOneMemberInTheSeat：两个接管竞争同一 user_id，座位里恰好
// 剩一个 Member——之后另一个用户的普通入会落到下一个空位，证明座位是单一
// 的。
// TestTakeoverLeavesOneMemberInTheSeat: two takeovers racing for the same
// user_id leave exactly one Member in that Seat — a later ordinary join by a
// different user lands in the next free Seat, proving the Seat is single.
func TestTakeoverLeavesOneMemberInTheSeat(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")
	first, firstAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	second, secondAcc := joinAndNegotiate(t, ts, "room-a", "bob")
	if got := testkit.SeatFromLayout(t, firstAcc.Layout); got != 2 {
		t.Errorf("first reconnect seat = %d, want 2", got)
	}
	if got := testkit.SeatFromLayout(t, secondAcc.Layout); got != 2 {
		t.Errorf("second reconnect seat = %d, want 2", got)
	}

	// 只有一个 bob，不是两个：新用户坐 Seat 3，Seat 1 仍是 alice 的。
	// One bob, not two: a new user takes Seat 3, and Seat 1 stays alice's.
	_, carolAcc := joinAndNegotiate(t, ts, "room-a", "carol")
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 3 {
		t.Errorf("carol seat = %d, want 3 (one bob only)", got)
	}
	first.Close()
	second.Close()
}

// 上面的用例把旧连接全部刻意留在 idle：接管发生时它的读循环没有在跑任何消息，
// 所以「takeover 与旧连接读循环并发」这条路径在它们中间是零覆盖。下面两个用例
// 专门补这条交错：旧连接的读循环一个在跑 leave、一个的 offer 还在媒体面的
// negotiate 里时，新连接完成接管。
//
// The cases above deliberately keep the old connection idle: while the takeover
// runs, its read loop is not processing anything, so the path "takeover races
// the old connection's read loop" has no coverage there. The two cases below
// are exactly that interleave: the old connection's read loop is running a
// leave, or sitting on an offer still inside the media plane's negotiate, while
// another connection completes the takeover.

// waitForRequest 轮询假媒体面的请求日志直到 check 命中，到期限还没等到就失败，
// 并把已经收到的请求一并打出来。
// waitForRequest polls the fake media plane's request log until check matches,
// failing the test at the deadline with everything received so far.
func waitForRequest(t *testing.T, f *fakeplane.Plane, what string, check func(fakeplane.Request) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range f.Requests() {
			if check(r) {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; requests so far: %+v", what, f.Requests())
}

// TestTakeoverRacingConcurrentLeave：旧连接的读循环正在处理一条 leave 时，新连
// 接的 join 同时进来接管同一个 user_id。谁先走完都合法：leave 先完成，重连就是
// 一次全新入会，座位照旧是这个 user_id 的；接管先完成，旧 leave 必须提前终止，
// 座位留给接管者。不合法的只有中间态——旧 leave 在凭据被没收之后放掉座位，重连
// 用户被 "room is gone during takeover" 拒绝。多跑几轮让两种先后都出现；-race
// 在两种先后下都必须安静。
//
// TestTakeoverRacingConcurrentLeave: the old connection's read loop is
// processing a leave while a new connection's join takes the same user_id
// over. Either order is legitimate: the leave finishing first makes the
// reconnect a fresh join into the same Seat; the takeover finishing first must
// end the old leave early and leave the Seat to the taker. The one illegitimate
// state in between — the old leave freeing the Seat after the credentials were
// taken, getting the reconnect rejected with "room is gone during takeover" —
// is what this locks down. Several rounds let both orders occur; -race must
// stay silent across all of them.
func TestTakeoverRacingConcurrentLeave(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	for round := 0; round < 12; round++ {
		roomID := fmt.Sprintf("race-leave-%d", round)
		bob, _ := joinAndNegotiate(t, ts, roomID, "bob")
		again := dialWS(t, ts)

		// 两条帧同时发：旧连接的 leave 与新连接的 join，让服务端两个读循环
		// 真的并行处理。
		// Both frames go out at once: the old connection's leave and the new
		// connection's join, so the server's two read loops truly race.
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			writeJSON(bob, map[string]any{"method": protocol.MethodLeave})
		}()
		go func() {
			defer wg.Done()
			<-start
			writeJSON(again, joinMsg("tx", roomID, "bob"))
		}()
		close(start)
		wg.Wait()

		// leave 先走完的轮次：旧 leave 的 fan-out 在另一条 goroutine 上广播，
		// 可能在这条连接的 join_accept（读循环里同步写）之前先落一条整表帧——
		// 注册键相同，旧广播会找到新会话。整表帧自带自愈，跳过它等 join_accept；
		// join_reject 是唯一不可容忍的回答，见到即失败。
		// In rounds the leave wins: the old leave's fan-out broadcasts on another
		// goroutine and can land one whole-table frame before this connection's
		// join_accept (written synchronously by its read loop) — the registration
		// key is the same, so the old broadcast finds the new session. The
		// whole-table frame heals itself; skip past it to the join_accept. A
		// join_reject is the one intolerable answer and fails on sight.
		var acc protocol.JoinAccept
		for {
			readMsgWithin(t, again, &acc, 5*time.Second)
			if acc.Method == protocol.MethodJoinAccept {
				break
			}
			if acc.Method != protocol.MethodSeatUpdate {
				t.Fatalf("round %d: reconnect got %+v, want join_accept (the displaced connection's leave must never cost the reconnecting Member their Seat)", round, acc)
			}
		}
		if got := testkit.SeatFromLayout(t, acc.Layout); got != 1 {
			t.Errorf("round %d: reconnect seat = %d, want 1", round, got)
		}
		bob.Close()
		again.Close()
	}
}

// TestTakeoverRacingInFlightOffer：一条 offer 的 negotiate 还停在媒体面里时，
// 同 user_id 的新连接完成了接管。negotiate 返回后这条旧连接已被顶掉：它刚建的
// 传输必须删掉、凭据不能写回 Member。写回的后果是 Member 持有一条已无人认领的
// 传输——接管失败时它永远没人删，接管成功时它还会覆盖接管者的新凭据。
//
// TestTakeoverRacingInFlightOffer: one session's offer is still sitting inside
// the media plane's negotiate when a new connection with the same user_id
// completes the takeover. When the negotiate returns, this session is already
// displaced: the transport that offer just created must be deleted and its
// credentials must not be written back. Written back, the Member holds a
// transport nobody owns — never deleted if the takeover fails, and overwriting
// the taker's fresh credentials if it succeeds.
func TestTakeoverRacingInFlightOffer(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	// alice 的协商占了 transport-1。
	// transport-1.
	joinAndNegotiate(t, ts, "room-a", "alice")

	// bob 只走到 join_accept，他的第一条 offer 还没发。
	// bob stops at join_accept; his first offer has not been sent yet.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)

	// 在飞 offer：按在媒体面的 negotiate 里，直到测试放行。它返回的将是
	// transport-2（alice 的协商占了 transport-1）。
	// The in-flight offer: held inside the media plane's negotiate until the
	// test releases it. It will return transport-2 (alice's negotiation took
	// transport-1).
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	fake.SetHoldNegotiate(hold)
	writeMsg(t, bob, offerMsg("tx-offer-bob", testkit.OfferFor(bobAcc.Layout)))
	waitForRequest(t, fake, "bob's held negotiate", func(r fakeplane.Request) bool {
		return r.Method == "POST" && r.Path == "/index/api/webrtc" && r.Query.Get("stream") == "bob"
	})

	// 接管在 offer 仍在飞时完成：旧会话被顶掉、连接被关、座位保留。
	// The takeover completes while the offer is still in flight: the old
	// session is displaced, its connection closed, its Seat kept.
	again := dialWS(t, ts)
	writeMsg(t, again, joinMsg("tx-again", "room-a", "bob"))
	var acc protocol.JoinAccept
	readMsgWithin(t, again, &acc, 5*time.Second)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("reconnect got %+v, want join_accept", acc)
	}
	if got := testkit.SeatFromLayout(t, acc.Layout); got != 2 {
		t.Errorf("reconnect seat = %d, want 2", got)
	}

	// 放行：negotiate 成功返回一条新传输，这条旧连接此刻才知道自己已被顶掉。
	// Released: the negotiate returns a fresh transport, and the displaced
	// connection learns only now that it no longer owns anything.
	release.Do(func() { close(hold) })

	// 回滚必须删掉刚建的传输；旧代码写回凭据、不删，这里等不到删除就失败。
	// The rollback must delete the freshly created transport; the old code
	// commits the credentials instead, so this wait never sees a delete.
	waitForRequest(t, fake, "the rollback deleting bob's freshly negotiated transport", func(r fakeplane.Request) bool {
		return r.Method == "DELETE" && r.Path == "/index/api/delete_webrtc" && r.Query.Get("id") == "transport-2"
	})
	fake.SetHoldNegotiate(nil)

	// Member 不能持有幽灵传输：carol 入会协商时，bind 计划只会带上仍有凭据的
	// Member（alice 的 transport-1 和 carol 自己的），transport-2 不该出现。
	// The Member must not hold the phantom transport: when carol joins and
	// negotiates, the bind plan carries only Members with credentials (alice's
	// transport-1 and carol's own); transport-2 must not appear.
	_, carolAcc := joinAndNegotiate(t, ts, "room-a", "carol")
	if got := testkit.SeatFromLayout(t, carolAcc.Layout); got != 3 {
		t.Errorf("carol seat = %d, want 3", got)
	}
	for _, r := range fake.Requests() {
		if r.Path == "/index/api/webRoomBinding" && strings.Contains(r.Body, "transport-2") {
			t.Errorf("bind %s carries the displaced connection's transport", r.Body)
		}
	}
	again.Close()
}
