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
	if tr := reg.RollbackShareStart("room-a", "alice", genA); tr != nil {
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
	tr := reg.RollbackShareStart("room-a", "bob", genB)
	if tr == nil || tr.Snapshot.ShareUserID != "" {
		t.Fatalf("owner rollback = %+v, want cleared snapshot", tr)
	}
	if reg.ShareOwned("room-a", "bob", genB) {
		t.Error("bob still owns the share after rollback")
	}
	if tr2 := reg.RollbackShareStart("room-a", "bob", genB); tr2 != nil {
		t.Errorf("second rollback = %+v, want nil", tr2)
	}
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
