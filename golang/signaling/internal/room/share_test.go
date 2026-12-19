package room

import (
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

func TestBuildSeatTableBindingsShareRow(t *testing.T) {
	l := layout.Build(3, 1)
	occupants := map[int]string{1: "alice", 2: "bob"}
	shareIndex := len(l.Mids) - 2
	videoMid := l.Mids[shareIndex].Mid
	audioMid := l.Mids[shareIndex+1].Mid

	// 无共享时 share 行是空声明。
	// Without a share the share row is an empty declaration.
	rows := BuildSeatTable(l, occupants, "", "alice")
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3 (Seat 2, Seat 3, share): %+v", len(rows), rows)
	}
	row := rows[len(rows)-1]
	if row.SeatID != ShareSeatID || row.VideoMid != videoMid || row.AudioMid != audioMid || row.RTPID != nil || row.Stream != nil {
		t.Errorf("no-share row = %+v, want empty share row with mids %s/%s", row, videoMid, audioMid)
	}

	// 有共享时非共享者的 share 行指向 <sharer>.share。
	// With a share, a non-sharer's share row points at <sharer>.share.
	rows = BuildSeatTable(l, occupants, "alice", "bob")
	row = rows[len(rows)-1]
	if row.SeatID != ShareSeatID || row.RTPID == nil || *row.RTPID != "alice.share" || row.Stream == nil || *row.Stream != "alice.share" {
		t.Errorf("viewer share row = %+v, want rtp_id/stream alice.share", row)
	}
	if rows[0].RTPID == nil || *rows[0].RTPID != "bob" || rows[1].RTPID != nil {
		t.Errorf("seat rows changed unexpectedly: %+v", rows[:2])
	}

	// 共享者自己的 share 行仍是空声明，防止他的观看连接订阅自己的源。
	// The sharer's own share row stays empty so their viewing connection never
	// subscribes to their own source.
	rows = BuildSeatTable(l, occupants, "alice", "alice")
	row = rows[len(rows)-1]
	if row.RTPID != nil || row.Stream != nil {
		t.Errorf("sharer's own share row = %+v, want empty declaration", row)
	}
}

func TestPublishGateShareStreams(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	// 房间已满，会员自己的流放行；没有共享时任何 .share 都拒绝。
	// The Room is full and a Member's own stream is allowed; with no share
	// every .share stream is rejected.
	if verdict := reg.PublishGate("room-a", "alice"); verdict != "" {
		t.Errorf("alice verdict = %q, want allowed", verdict)
	}
	if verdict := reg.PublishGate("room-a", "bob"); verdict != "" {
		t.Errorf("bob verdict = %q, want allowed", verdict)
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share allowed with no active share")
	}
	if verdict := reg.PublishGate("room-a", "bob.share"); verdict == "" {
		t.Error("bob.share allowed with no active share")
	}
	if verdict := reg.PublishGate("room-a", "mallory"); verdict == "" {
		t.Error("undeclared member allowed in a full room")
	}
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	// 满员时当前占槽者的 .share 仍放行；其他 Member 与未共享的 .share 都
	// 拒绝；点号不能把不存在的用户伪装成 Member。
	// The current sharer's .share is allowed even when full; another Member's
	// or inactive .share is refused, and a dot cannot turn an unknown user
	// into a Member.
	for _, tc := range []struct {
		stream string
		allow  bool
	}{
		{"alice", true},
		{"bob", true},
		{"alice.share", true},
		{"bob.share", false},
		{"mallory.share", false},
		{"alice.share.share", false},
		{"alice.share.", false},
		{"alice.", false},
		{".share", false},
		{"mallory", false},
	} {
		verdict := reg.PublishGate("room-a", tc.stream)
		if tc.allow && verdict != "" {
			t.Errorf("%s verdict = %q, want allowed", tc.stream, verdict)
		}
		if !tc.allow && verdict == "" {
			t.Errorf("%s allowed, want rejected", tc.stream)
		}
	}
	reg.ReleaseShareClaim("room-a", "alice", gen)
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share still allowed after the claim was released")
	}

	// 带点的 userId 不合法，不能借此冒充 Member。
	// A dotted user_id is invalid and cannot impersonate a Member.
	if _, _, err := reg.Join("room-a", "alice.share", roomTestToken); err == nil {
		t.Fatal("Join accepted a dotted user_id")
	} else if je, ok := err.(*JoinError); !ok || je.Code != protocol.ErrCodeInvalidArgument {
		t.Fatalf("dotted Join err = %v, want INVALID_ARGUMENT", err)
	}
}

func TestPublishGateRejectsShareOfDepartingOwner(t *testing.T) {
	reg := NewRegistry(3)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed for alice")
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict != "" {
		t.Errorf("alice.share verdict = %q, want allowed while alice is the sharer", verdict)
	}
	// 共享者离开后，即使槽位还没被清掉（离开清槽另属离开与接管一票），
	// 发布准入也不能再放行一个已经不在 Room 里的 Member。
	// After the sharer leaves, even while the slot is not yet cleared (clearing
	// on leave belongs to leave/takeover), the publish gate must not allow a
	// Member who is no longer in the Room.
	reg.Leave("room-a", "alice")
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("alice.share still allowed after alice left the Room")
	}
	if verdict := reg.PublishGate("room-a", "bob"); verdict != "" {
		t.Errorf("bob verdict = %q, want allowed", verdict)
	}
}

func TestPlanJoinCarriesActiveShareRow(t *testing.T) {
	reg := NewRegistry(3)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed for the owner")
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}

	plan, err := reg.PlanJoin("room-a", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Binds) != 2 {
		t.Fatalf("got %d binds, want 2 (bob then alice): %+v", len(plan.Binds), plan.Binds)
	}
	bobRow := plan.Binds[0].Seats[len(plan.Binds[0].Seats)-1]
	if bobRow.SeatID != ShareSeatID || bobRow.RTPID == nil || *bobRow.RTPID != "alice.share" || bobRow.Stream == nil || *bobRow.Stream != "alice.share" {
		t.Errorf("bob's share row = %+v, want alice.share", bobRow)
	}
	aliceRow := plan.Binds[1].Seats[len(plan.Binds[1].Seats)-1]
	if aliceRow.RTPID != nil || aliceRow.Stream != nil {
		t.Errorf("alice's share row = %+v, want empty declaration", aliceRow)
	}
}

func TestShareCommitAndStop(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	reg.CommitTransport("room-a", "bob", "transport-2", "token-2")

	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ClaimShare("room-a", "bob"); err == nil || err.(*JoinError).Code != protocol.ErrCodeShareBusy {
		t.Fatalf("second claim err = %v, want SHARE_BUSY", err)
	}
	if _, err := reg.ClaimShare("room-a", "alice"); err == nil || err.(*JoinError).Code != protocol.ErrCodeShareBusy {
		t.Fatalf("repeat claim err = %v, want SHARE_BUSY", err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen+99, "x", "y"); ok {
		t.Fatal("CommitShare succeeded with a stale generation")
	}
	tr, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token")
	if !ok || tr == nil {
		t.Fatal("CommitShare failed for the owner")
	}
	if tr.Snapshot.ShareUserID != "alice" || tr.Snapshot.ShareResolved {
		t.Errorf("committed snapshot share = %q/%v, want alice/false", tr.Snapshot.ShareUserID, tr.Snapshot.ShareResolved)
	}
	if len(tr.Binds) != 2 {
		t.Fatalf("commit transition has %d binds, want 2", len(tr.Binds))
	}
	if row := tr.Binds[0].Seats[len(tr.Binds[0].Seats)-1]; row.RTPID != nil {
		t.Errorf("alice's rebind share row = %+v, want empty", row)
	}
	if row := tr.Binds[1].Seats[len(tr.Binds[1].Seats)-1]; row.RTPID == nil || *row.RTPID != "alice.share" {
		t.Errorf("bob's rebind share row = %+v, want alice.share", row)
	}

	if _, _, _, err := reg.StopShare("room-a", "bob"); err == nil || err.(*JoinError).Code != protocol.ErrCodeNotSharing {
		t.Fatalf("bob stop err = %v, want NOT_SHARING", err)
	}
	stop, transportID, token, err := reg.StopShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if transportID != "share-transport" || token != "share-token" {
		t.Errorf("stop returned %q/%q, want share-transport/share-token", transportID, token)
	}
	if stop.Snapshot.ShareUserID != "" || stop.Snapshot.ShareResolved {
		t.Errorf("stopped snapshot share = %q/%v, want empty/false", stop.Snapshot.ShareUserID, stop.Snapshot.ShareResolved)
	}
	for _, b := range stop.Binds {
		if row := b.Seats[len(b.Seats)-1]; row.RTPID != nil || row.Stream != nil {
			t.Errorf("rebind after stop for %s = %+v, want empty share row", b.UserID, row)
		}
	}
	if _, _, _, err := reg.StopShare("room-a", "alice"); err == nil || err.(*JoinError).Code != protocol.ErrCodeNotSharing {
		t.Fatalf("repeat stop err = %v, want NOT_SHARING", err)
	}
}

func TestSetResolutionShareStreamOnlyFlipsShareFlag(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed")
	}

	snap := reg.SetResolution("room-a", "alice.share", true)
	if snap == nil || snap.ShareUserID != "alice" || !snap.ShareResolved {
		t.Fatalf("snap = %+v, want share resolved for alice", snap)
	}
	if resolved, ok := reg.MemberResolved("room-a", "alice"); !ok || resolved {
		t.Errorf("alice Seat resolved = %v/%v, want false/true (share flag is separate)", resolved, ok)
	}
	if st := snap.Seats[1]; st.UserID != "alice" || st.Resolved {
		t.Errorf("alice SeatState = %+v, want unresolved occupant", st)
	}
	if got := reg.SetResolution("room-a", "alice.share", true); got != nil {
		t.Errorf("repeat share resolution = %+v, want nil (no flip)", got)
	}
	if got := reg.SetResolution("room-a", "bob.share", true); got != nil {
		t.Errorf("wrong sharer share resolution = %+v, want nil", got)
	}
	if got := reg.SetResolution("room-a", "alice", true); got == nil || !got.Seats[1].Resolved || !got.ShareResolved {
		t.Errorf("seat resolution snapshot = %+v, want seat resolved and share flag kept", got)
	}
	if snap := reg.SetResolution("room-a", "alice.share", false); snap == nil || snap.ShareResolved {
		t.Errorf("deregister snapshot = %+v, want share unresolved", snap)
	}
}

func TestRollbackShareStartIsNarrowAndGenerationGuarded(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	genA, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	// 模拟这次开始期间共享被停掉、随后另一位 Member 建立了新的共享。
	// Simulate the share stopped while this start was in flight and another
	// Member claiming a new one.
	if _, _, _, err := reg.StopShare("room-a", "alice"); err != nil {
		t.Fatal(err)
	}
	genB, err := reg.ClaimShare("room-a", "bob")
	if err != nil {
		t.Fatal(err)
	}
	reg.ReleaseShareClaim("room-a", "alice", genA)
	if tr, _ := reg.RollbackShareStartState("room-a", "alice", genA); tr != nil {
		t.Fatalf("stale rollback = %+v, want nil", tr)
	}
	if user, _, _ := reg.ShareOwner("room-a"); user != "bob" {
		t.Errorf("share owner = %q after stale rollback, want bob", user)
	}
	if !reg.ShareOwned("room-a", "bob", genB) {
		t.Error("bob no longer owns the share")
	}
	// 当前所有者自己的回滚清掉槽与凭据并返回还原绑定。
	// The current owner's own rollback clears slot and credentials and
	// returns the restore binds.
	if _, ok := reg.CommitShare("room-a", "bob", genB, "share-b", "tok-b"); !ok {
		t.Fatal("CommitShare failed for bob")
	}
	tr, _ := reg.RollbackShareStartState("room-a", "bob", genB)
	if tr == nil || tr.Snapshot.ShareUserID != "" {
		t.Fatalf("owner rollback = %+v, want cleared snapshot", tr)
	}
	if reg.ShareOwned("room-a", "bob", genB) {
		t.Error("bob still owns the share after rollback")
	}
	if tr2, _ := reg.RollbackShareStartState("room-a", "bob", genB); tr2 != nil {
		t.Errorf("second rollback = %+v, want nil", tr2)
	}
}

// shareReadyRoom 建一个两人房并把共享槽交给 alice，返回该轮的代数供测试
// 后续构造迟到的回滚或新共享。transports 一并为两人记上会议与共享凭据。
// shareReadyRoom builds a two-member Room with the share slot held by alice,
// returning that claim's generation so tests can arm a late rollback or a new
// share. Meeting and share credentials are recorded for both members.
func shareReadyRoom(t *testing.T) (reg *Registry, gen uint64) {
	t.Helper()
	reg = NewRegistry(3)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	reg.CommitTransport("room-a", "bob", "transport-2", "token-2")
	var err error
	gen, err = reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed for alice")
	}
	return reg, gen
}

func TestLeaveSharerClearsShareSlotAndRestoresEmptyBindRow(t *testing.T) {
	reg, gen := shareReadyRoom(t)

	ev := reg.Leave("room-a", "alice")
	if ev == nil {
		t.Fatal("Leave returned nil")
	}
	if ev.TransportID != "transport-1" || ev.Token != "token-1" {
		t.Errorf("leave meeting credentials = %q/%q, want transport-1/token-1", ev.TransportID, ev.Token)
	}
	if ev.ShareTransportID != "share-transport" || ev.ShareToken != "share-token" {
		t.Errorf("leave share credentials = %q/%q, want share-transport/share-token", ev.ShareTransportID, ev.ShareToken)
	}
	if ev.Snapshot.ShareUserID != "" || ev.Snapshot.ShareResolved {
		t.Errorf("leave snapshot share = %q/%v, want empty/false", ev.Snapshot.ShareUserID, ev.Snapshot.ShareResolved)
	}
	if user, resolved, ok := reg.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after share leave = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	// 旧代数的回滚与归属检查都失效，槽空出来可被剩下的人重新开始。
	// The old generation's rollback and ownership check are stale, and the
	// freed slot can be claimed by a remaining member.
	if reg.ShareOwned("room-a", "alice", gen) {
		t.Error("departed sharer still owns the share slot")
	}
	if tr, _ := reg.RollbackShareStartState("room-a", "alice", gen); tr != nil {
		t.Errorf("departed sharer rollback = %+v, want nil", tr)
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("departed sharer's .share still allowed")
	}
	genBob, err := reg.ClaimShare("room-a", "bob")
	if err != nil {
		t.Fatalf("bob claim after sharer left: %v", err)
	}
	tr, ok := reg.CommitShare("room-a", "bob", genBob, "share-b", "token-b")
	if !ok {
		t.Fatal("CommitShare failed for bob")
	}
	if len(tr.Binds) != 1 || tr.Binds[0].UserID != "bob" {
		t.Fatalf("binds after bob starts = %+v, want only bob", tr.Binds)
	}
	// bob 自己的共享行是空声明。
	// bob's own share row is an empty declaration.
	if row := tr.Binds[0].Seats[len(tr.Binds[0].Seats)-1]; row.RTPID != nil || row.Stream != nil {
		t.Errorf("bob's own share row = %+v, want empty", row)
	}

	// 重复离开是空操作：不会第二次清槽或影响 bob 的新共享。
	// A repeated leave is a no-op: it neither clears the slot again nor
	// disturbs bob's new share.
	if again := reg.Leave("room-a", "alice"); again != nil {
		t.Errorf("second leave = %+v, want nil", again)
	}
	if user, _, _ := reg.ShareOwner("room-a"); user != "bob" {
		t.Errorf("share owner after repeated leave = %q, want bob", user)
	}
}

func TestLeaveNonSharerKeepsShareIntact(t *testing.T) {
	reg, gen := shareReadyRoom(t)

	ev := reg.Leave("room-a", "bob")
	if ev == nil {
		t.Fatal("Leave returned nil")
	}
	if ev.Snapshot.ShareUserID != "alice" || ev.Snapshot.ShareResolved {
		t.Errorf("snapshot share after non-sharer left = %q/%v, want alice/false", ev.Snapshot.ShareUserID, ev.Snapshot.ShareResolved)
	}
	if user, _, ok := reg.ShareOwner("room-a"); !ok || user != "alice" {
		t.Errorf("share owner after non-sharer left = %q/%v, want alice/true", user, ok)
	}
	if !reg.ShareOwned("room-a", "alice", gen) {
		t.Error("alice lost share ownership when non-sharer left")
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict != "" {
		t.Errorf("alice.share verdict = %q, want allowed", verdict)
	}
}

func TestLeaveLastSharerDestroysRoomAndClearsShare(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed")
	}
	ev := reg.Leave("room-a", "alice")
	if ev == nil {
		t.Fatal("Leave returned nil")
	}
	if !ev.RoomGone {
		t.Error("last leave did not report RoomGone")
	}
	if ev.Snapshot.ShareUserID != "" || ev.Snapshot.ShareResolved {
		t.Errorf("room-gone snapshot share = %q/%v, want empty/false", ev.Snapshot.ShareUserID, ev.Snapshot.ShareResolved)
	}
	if _, _, ok := reg.ShareOwner("room-a"); ok {
		t.Error("Room survived last sharer's leave")
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("destroyed Room's .share still allowed")
	}
}

func TestDeposeSharerClearsShareSlotAndFreesIt(t *testing.T) {
	reg, gen := shareReadyRoom(t)

	res, ok := reg.DeposeWithShare("room-a", "alice")
	if !ok {
		t.Fatal("DeposeWithShare returned false for a present Member")
	}
	if res.TransportID != "transport-1" || res.Token != "token-1" {
		t.Errorf("deposed meeting credentials = %q/%q, want transport-1/token-1", res.TransportID, res.Token)
	}
	if user, resolved, ok := reg.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after Depose = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
	if reg.ShareOwned("room-a", "alice", gen) {
		t.Error("deposed sharer still owns the share slot")
	}
	if tr, _ := reg.RollbackShareStartState("room-a", "alice", gen); tr != nil {
		t.Errorf("deposed stale rollback = %+v, want nil", tr)
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("deposed sharer's .share still allowed")
	}
	// 槽空出来，另一位 Member 可以开始新共享。
	// The freed slot can be claimed by another Member.
	if _, err := reg.ClaimShare("room-a", "bob"); err != nil {
		t.Fatalf("bob claim after Depose: %v", err)
	}
}

func TestDeposeWithShareReturnsAndClearsShareCredentials(t *testing.T) {
	reg, _ := shareReadyRoom(t)

	res, ok := reg.DeposeWithShare("room-a", "alice")
	if !ok {
		t.Fatal("DeposeWithShare returned false")
	}
	if res.TransportID != "transport-1" || res.Token != "token-1" {
		t.Errorf("deposed meeting credentials = %q/%q, want transport-1/token-1", res.TransportID, res.Token)
	}
	if res.ShareTransportID != "share-transport" || res.ShareToken != "share-token" {
		t.Errorf("deposed share credentials = %q/%q, want share-transport/share-token", res.ShareTransportID, res.ShareToken)
	}
	// 第二次 Depose 时 Member 仍在，但会议与共享凭据都已清空，不能再交出上一次的传输。
	// On a second Depose the Member is still there, but both the meeting and
	// share credentials are empty: the previous transports are not handed out twice.
	again, ok := reg.DeposeWithShare("room-a", "alice")
	if !ok {
		t.Fatal("second DeposeWithShare returned false")
	}
	if again != (DeposeResult{}) {
		t.Errorf("second DeposeWithShare = %+v, want all credentials cleared", again)
	}
	if user, resolved, ok := reg.ShareOwner("room-a"); !ok || user != "" || resolved {
		t.Errorf("share owner after second Depose = %q/%v/%v, want empty/false/true", user, resolved, ok)
	}
}

func TestDeposeNonSharerKeepsShareIntact(t *testing.T) {
	reg, _ := shareReadyRoom(t)

	res, ok := reg.DeposeWithShare("room-a", "bob")
	if !ok || res.TransportID != "transport-2" || res.Token != "token-2" {
		t.Fatalf("DeposeWithShare bob = %q/%q/%v, want transport-2/token-2/true", res.TransportID, res.Token, ok)
	}
	if user, _, _ := reg.ShareOwner("room-a"); user != "alice" {
		t.Errorf("share owner after non-sharer Depose = %q, want alice", user)
	}
}

func TestRollbackJoinRemovingSharerClearsShareAndRestoresEmptyRow(t *testing.T) {
	reg, gen := shareReadyRoom(t)

	// 回滚把共享者移出房间时，共享槽与快照一起清掉，碰过的 Member 整表恢复
	// 为空共享行。这条路径与 Leave 共用同一份离开清理。
	// When a rollback removes the sharer, the share slot and snapshot are
	// cleared together and touched Members get an empty share row. This path
	// shares the leave cleanup with Leave.
	restores := reg.RollbackJoin("room-a", "alice", []string{"bob"})
	if user, _, ok := reg.ShareOwner("room-a"); !ok || user != "" {
		t.Errorf("share owner after rollback removed sharer = %q/%v, want empty/true", user, ok)
	}
	if reg.ShareOwned("room-a", "alice", gen) {
		t.Error("rolled-back sharer still owns the share")
	}
	if len(restores) != 1 || restores[0].UserID != "bob" {
		t.Fatalf("restores = %+v, want only bob", restores)
	}
	if row := restores[0].Seats[len(restores[0].Seats)-1]; row.SeatID != ShareSeatID || row.RTPID != nil || row.Stream != nil {
		t.Errorf("bob restore share row = %+v, want empty share row", row)
	}
}

func TestClearDropsSharedRoomState(t *testing.T) {
	reg, _ := shareReadyRoom(t)
	reg.Clear()
	if _, _, ok := reg.ShareOwner("room-a"); ok {
		t.Error("share state survived Clear")
	}
	if verdict := reg.PublishGate("room-a", "alice.share"); verdict == "" {
		t.Error("cleared Room's .share still allowed")
	}
	if reg.ShareOwned("room-a", "alice", 1) {
		t.Error("share ownership survived Clear")
	}
}

// shareRecordingRoom 建一个两人房，alice 是 Host，bob 正在共享且 Source 已就绪，
// alice 正录着这路 Share。返回该次共享占槽的代数。
// shareRecordingRoom builds a two-member Room where alice is Host, bob is
// sharing with the Share Source resolved, and alice records that Share.
// Returns the generation of that share claim.
func shareRecordingRoom(t *testing.T) (*Registry, uint64) {
	t.Helper()
	reg := NewRegistry(3)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	reg.CommitTransport("room-a", "bob", "transport-2", "token-2")
	gen, err := reg.ClaimShare("room-a", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "bob", gen, "share-bob", "tok-bob"); !ok {
		t.Fatal("CommitShare failed for bob")
	}
	if snap := reg.SetResolution("room-a", "bob.share", true); snap == nil || !snap.ShareResolved {
		t.Fatalf("share resolution snapshot = %+v, want resolved", snap)
	}
	snap, err := reg.BeginRecording("room-a", "alice", "", true)
	if err != nil {
		t.Fatalf("BeginRecording share: %v", err)
	}
	if snap.RecordingUserID != "bob" || !snap.RecordingShare {
		t.Fatalf("share recording snapshot = %+v, want bob share recording", snap)
	}
	return reg, gen
}

func assertStoppedShareRecording(t *testing.T, stopped *StoppedRecording) {
	t.Helper()
	if stopped == nil {
		t.Fatal("StoppedRecording = nil, want the share recording reported")
	}
	if stopped.UserID != "bob" || !stopped.Share || !stopped.DeliverPreview {
		t.Fatalf("StoppedRecording = %+v, want bob/share/deliverPreview", stopped)
	}
}

func TestRollbackShareStartStopsShareRecording(t *testing.T) {
	reg, gen := shareRecordingRoom(t)
	tr, _ := reg.RollbackShareStartState("room-a", "bob", gen)
	if tr == nil {
		t.Fatal("RollbackShareStartState returned nil for the current claim")
	}
	assertStoppedShareRecording(t, tr.StoppedRecording)
	if tr.Snapshot.ShareUserID != "" || tr.Snapshot.ShareResolved {
		t.Errorf("rollback snapshot share = %q/%v, want cleared", tr.Snapshot.ShareUserID, tr.Snapshot.ShareResolved)
	}
	if tr.Snapshot.RecordingUserID != "" || tr.Snapshot.RecordingShare {
		t.Errorf("rollback snapshot recording = %q/%v, want cleared", tr.Snapshot.RecordingUserID, tr.Snapshot.RecordingShare)
	}
	if reg.RecordingStillTarget("room-a", "bob", true) {
		t.Error("recording slot still names the rolled-back share")
	}
}

func TestReleaseShareClaimStopsShareRecording(t *testing.T) {
	reg, gen := shareRecordingRoom(t)
	tr := reg.ReleaseShareClaim("room-a", "bob", gen)
	if tr == nil {
		t.Fatal("ReleaseShareClaim returned nil for the current claim")
	}
	assertStoppedShareRecording(t, tr.StoppedRecording)
	if tr.Snapshot.ShareUserID != "" || tr.Snapshot.ShareResolved {
		t.Errorf("release snapshot share = %q/%v, want cleared", tr.Snapshot.ShareUserID, tr.Snapshot.ShareResolved)
	}
	if tr.Snapshot.RecordingUserID != "" || tr.Snapshot.RecordingShare {
		t.Errorf("release snapshot recording = %q/%v, want cleared", tr.Snapshot.RecordingUserID, tr.Snapshot.RecordingShare)
	}
}

func TestStopShareAndDeposeStopShareRecording(t *testing.T) {
	t.Run("stop share", func(t *testing.T) {
		reg, _ := shareRecordingRoom(t)
		tr, transportID, token, err := reg.StopShare("room-a", "bob")
		if err != nil {
			t.Fatal(err)
		}
		if transportID != "share-bob" || token != "tok-bob" {
			t.Errorf("stop shared transport = %q/%q, want share-bob/tok-bob", transportID, token)
		}
		assertStoppedShareRecording(t, tr.StoppedRecording)
		if tr.Snapshot.RecordingUserID != "" || tr.Snapshot.RecordingShare {
			t.Errorf("stop snapshot recording = %q/%v, want cleared", tr.Snapshot.RecordingUserID, tr.Snapshot.RecordingShare)
		}
	})

	t.Run("depose sharer", func(t *testing.T) {
		reg, _ := shareRecordingRoom(t)
		res, ok := reg.DeposeWithShare("room-a", "bob")
		if !ok {
			t.Fatal("DeposeWithShare returned false for bob")
		}
		assertStoppedShareRecording(t, res.StoppedRecording)
		snap := reg.RoomState("room-a")
		if snap == nil || snap.ShareUserID != "" || snap.ShareResolved || snap.RecordingUserID != "" || snap.RecordingShare {
			t.Fatalf("snapshot after sharer depose = %+v, want share and recording cleared", snap)
		}
		if snap.HostUserID != "alice" {
			t.Errorf("host after sharer depose = %q, want alice", snap.HostUserID)
		}
	})
}

func TestRollbackShareStartStateReportsPriorResolved(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if snap := reg.SetResolution("room-a", "alice.share", true); snap == nil || !snap.ShareResolved {
		t.Fatalf("SetResolution = %+v, want share resolved", snap)
	}
	tr, wasResolved := reg.RollbackShareStartState("room-a", "alice", gen)
	if tr == nil || !wasResolved {
		t.Fatalf("rollback state = %+v/%v, want transition and wasResolved", tr, wasResolved)
	}
	if tr.Snapshot.ShareUserID != "" || tr.Snapshot.ShareResolved {
		t.Errorf("rollback snapshot = %+v, want cleared share", tr.Snapshot)
	}
	// 过期的代与会话返回 nil/false，不报告成旧共享的可见状态。
	// A stale generation returns nil/false and never reports old share visibility.
	tr2, resolved2 := reg.RollbackShareStartState("room-a", "alice", gen)
	if tr2 != nil || resolved2 {
		t.Errorf("stale rollback state = %+v/%v, want nil/false", tr2, resolved2)
	}
}

func TestEmptyShareTransitionOnlyWhenSlotEmpty(t *testing.T) {
	reg := NewRegistry(2)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-a", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	reg.CommitTransport("room-a", "alice", "transport-1", "token-1")
	reg.CommitTransport("room-a", "bob", "transport-2", "token-2")

	tr, ok := reg.EmptyShareTransition("room-a")
	if !ok || tr == nil {
		t.Fatalf("EmptyShareTransition on idle slot = %+v/%v, want plan/true", tr, ok)
	}
	if tr.Snapshot.ShareUserID != "" || tr.Snapshot.ShareResolved {
		t.Errorf("idle transition snapshot = %+v, want empty share", tr.Snapshot)
	}
	if len(tr.Binds) != 2 {
		t.Fatalf("idle transition binds = %+v, want 2 members", tr.Binds)
	}
	for _, b := range tr.Binds {
		if row := b.Seats[len(b.Seats)-1]; row.SeatID != ShareSeatID || row.RTPID != nil || row.Stream != nil {
			t.Errorf("idle bind %s share row = %+v, want empty", b.UserID, row)
		}
	}

	gen, err := reg.ClaimShare("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.CommitShare("room-a", "alice", gen, "share-transport", "share-token"); !ok {
		t.Fatal("CommitShare failed")
	}
	if tr, ok := reg.EmptyShareTransition("room-a"); ok || tr != nil {
		t.Errorf("EmptyShareTransition while active = %+v/%v, want nil/false", tr, ok)
	}
	if _, _, _, err := reg.StopShare("room-a", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.EmptyShareTransition("room-a"); !ok {
		t.Error("EmptyShareTransition after stop = false, want empty restore plan")
	}
	if _, ok := reg.EmptyShareTransition("room-missing"); ok {
		t.Error("EmptyShareTransition for a missing room = true")
	}
}
