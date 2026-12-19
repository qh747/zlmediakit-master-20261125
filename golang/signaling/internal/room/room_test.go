package room

import (
	"regexp"
	"strconv"
	"sync"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// roomTestToken 是本文件里每次直接 Join 都带的 Room 口令。空串不再能创建
// 无口令的开放房间。
// roomTestToken is the Room password every direct Join in this file carries.
// Empty no longer creates an open Room.
const roomTestToken = "testpass1"

// roomStep 是一次 registry 操作，加上按 Layout 里的洞推出的 Member 座位；被
// 拒时还带期望的错误码。
// roomStep is one registry operation and the Member's Seat as revealed by the
// hole in their Layout, plus the error code when rejected.
type roomStep struct {
	// "join" 或 "leave"。
	// "join" or "leave".
	kind string
	user string
	// 成功入会时的期望座位；0 表示跳过检查。
	// for a successful join; 0 skips the check.
	wantSeat int
	// 期望的错误码；为空表示成功。
	// expected error code; empty means success.
	wantErr string
}

func runRoomSteps(t *testing.T, maxPeers int, steps []roomStep) {
	t.Helper()
	reg := NewRegistry(maxPeers)
	const roomID = "room-a"
	for i, s := range steps {
		switch s.kind {
		case "join":
			_, l, err := reg.Join(roomID, s.user, roomTestToken)
			if s.wantErr != "" {
				je, ok := err.(*JoinError)
				if !ok {
					t.Fatalf("step %d (%s %s): err = %v (%T), want JoinError %s", i, s.kind, s.user, err, err, s.wantErr)
				}
				if je.Code != s.wantErr {
					t.Fatalf("step %d (%s %s): code = %s, want %s", i, s.kind, s.user, je.Code, s.wantErr)
				}
				continue
			}
			if err != nil {
				t.Fatalf("step %d (%s %s): %v", i, s.kind, s.user, err)
			}
			if s.wantSeat != 0 {
				if got := testkit.SeatFromLayout(t, l); got != s.wantSeat {
					t.Fatalf("step %d (%s %s): seat = %d, want %d (mids %v)", i, s.kind, s.user, got, s.wantSeat, l.Mids)
				}
			}
		case "leave":
			reg.Leave(roomID, s.user)
		default:
			t.Fatalf("step %d: unknown kind %q", i, s.kind)
		}
	}
}

func TestRoomSeatAllocation(t *testing.T) {
	cases := []struct {
		name     string
		maxPeers int
		steps    []roomStep
	}{
		{
			name:     "lowest free seat on first joins",
			maxPeers: 4,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "bob", wantSeat: 2},
				{kind: "join", user: "carol", wantSeat: 3},
			},
		},
		{
			name:     "released seat is reused before a higher one",
			maxPeers: 3,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "bob", wantSeat: 2},
				{kind: "join", user: "carol", wantSeat: 3},
				{kind: "leave", user: "bob"},
				{kind: "join", user: "dave", wantSeat: 2},
				{kind: "leave", user: "alice"},
				{kind: "join", user: "eve", wantSeat: 1},
			},
		},
		{
			name:     "room full rejects and leaves the room untouched",
			maxPeers: 2,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "bob", wantSeat: 2},
				{kind: "join", user: "carol", wantErr: protocol.ErrCodeRoomFull},
				// 被拒的入会什么都没消耗：一次离开恰好空出一个座位，房间又
				// 在两人处满员。
				// The rejected join consumed nothing: one leave frees
				// exactly one seat, and the room is full again at two.
				{kind: "join", user: "carol", wantErr: protocol.ErrCodeRoomFull},
				{kind: "leave", user: "alice"},
				{kind: "join", user: "carol", wantSeat: 1},
				{kind: "join", user: "dave", wantErr: protocol.ErrCodeRoomFull},
			},
		},
		{
			name:     "last leave destroys the room, next join starts fresh",
			maxPeers: 3,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "bob", wantSeat: 2},
				{kind: "leave", user: "bob"},
				{kind: "leave", user: "alice"},
				{kind: "join", user: "carol", wantSeat: 1},
			},
		},
		{
			name:     "repeated leave frees a seat only once",
			maxPeers: 2,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "leave", user: "alice"},
				{kind: "leave", user: "alice"},
				{kind: "join", user: "bob", wantSeat: 1},
				{kind: "join", user: "carol", wantSeat: 2},
			},
		},
		{
			name:     "duplicate user_id is rejected and the seat is kept",
			maxPeers: 3,
			steps: []roomStep{
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "alice", wantErr: protocol.ErrCodeDuplicateUser},
				{kind: "join", user: "bob", wantSeat: 2},
			},
		},
		{
			name:     "occupancy is irrelevant to the layout slot",
			maxPeers: 3,
			steps: []roomStep{
				// Seat 3 空着，它的那对 m-line 仍在 Layout 里。
				// Seat 3 is empty, yet its Slot pair is in the Layout.
				{kind: "join", user: "alice", wantSeat: 1},
				{kind: "join", user: "bob", wantSeat: 2},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runRoomSteps(t, c.maxPeers, c.steps)
		})
	}
}

func TestRoomLayoutHasEveryRemoteSlot(t *testing.T) {
	reg := NewRegistry(3)
	_, alice, err := reg.Join("room-a", "alice", roomTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(alice.Mids); got != 2*3+2 {
		t.Fatalf("alice got %d mids, want %d", got, 2*3+2)
	}
	// Seat 3 没人坐却照样有自己的一对 m-line：占没占人从来不影响 Layout。mid
	// 值早已不含座位含义，所以这里检查的是出现了哪些 seat_id。
	// Seat 3 is unoccupied but still gets an m-line pair, because occupancy has
	// never mattered to the Layout. mid values carry no seat meaning any more,
	// so the check is on the seat_ids present.
	got := testkit.SeatIDs(alice)
	if !got["2"] || !got["3"] {
		t.Errorf("empty seat 3 missing from alice's layout: %v", alice.Mids)
	}
	// alice 自己的座位是唯一缺席的那个，也只有那一个。
	// alice's own Seat is the one that is absent, and only that one.
	if got["1"] {
		t.Errorf("own seat 1 leaked into alice's layout: %v", alice.Mids)
	}
	if len(got) != 2 {
		t.Errorf("alice's layout names %d seats, want 2 (own seat excluded): %v", len(got), alice.Mids)
	}
	// 尾部 Share Slot 不属于任何 Seat：seat_id 留空，不会混进座位集合。
	// The tail Share Slot belongs to no Seat: its seat_id is empty and it
	// never joins the seat set.
	shareVideo := alice.Mids[len(alice.Mids)-2]
	if shareVideo.Kind != layout.KindShare || shareVideo.SeatID != nil ||
		shareVideo.Type != layout.TypeVideo || shareVideo.Direction != layout.DirectionRecvonly {
		t.Errorf("alice's tail share video = %+v, want video recvonly share slot with null seat_id", shareVideo)
	}
	shareAudio := alice.Mids[len(alice.Mids)-1]
	if shareAudio.Kind != layout.KindShare || shareAudio.SeatID != nil ||
		shareAudio.Type != layout.TypeAudio || shareAudio.Direction != layout.DirectionRecvonly {
		t.Errorf("alice's tail share audio = %+v, want audio recvonly share slot with null seat_id", shareAudio)
	}
	// mid 值从 0 连续编号，浏览器才写得出来。
	// mid values run contiguously from 0, which is what a browser can build.
	for i, m := range alice.Mids {
		if m.Mid != strconv.Itoa(i) {
			t.Errorf("mids[%d] = %q, want %q (contiguous): %v", i, m.Mid, strconv.Itoa(i), alice.Mids)
		}
	}
}

func TestJoinGeneratesRoomID(t *testing.T) {
	reg := NewRegistry(3)
	generated := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	id1, layout1, err := reg.Join("", "alice", roomTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if !generated.MatchString(id1) {
		t.Errorf("generated room_id %q violates the permitted character set", id1)
	}
	if got := testkit.SeatFromLayout(t, layout1); got != 1 {
		t.Errorf("alice seat = %d, want 1", got)
	}

	// 第二次不带房间的入会拿到自己生成的房间，不是 alice 的。
	// A second room-less join gets its own generated room, not alice's.
	id2, _, err := reg.Join("", "bob", roomTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if id2 == id1 {
		t.Errorf("two generated room ids collided: %q", id1)
	}

	// 返回的 id 就是那个生成房间的地址。
	// The returned id addresses the generated room.
	_, layout3, err := reg.Join(id1, "carol", roomTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.SeatFromLayout(t, layout3); got != 2 {
		t.Errorf("carol seat = %d, want 2 in generated room %q", got, id1)
	}
}

func TestJoinRejectsBadIDs(t *testing.T) {
	cases := []struct {
		name   string
		roomID string
		userID string
	}{
		{name: "room_id with slash", roomID: "a/b", userID: "alice"},
		{name: "room_id with space", roomID: "a b", userID: "alice"},
		{name: "room_id with non-ascii", roomID: "会议室", userID: "alice"},
		{name: "room_id with plus", roomID: "a+b", userID: "alice"},
		{name: "user_id empty", roomID: "room-a", userID: ""},
		{name: "user_id with space", roomID: "room-a", userID: "ali ce"},
		{name: "user_id with slash", roomID: "room-a", userID: "a/b"},
		{name: "user_id with dot", roomID: "room-a", userID: "a.b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reg := NewRegistry(3)
			_, _, err := reg.Join(c.roomID, c.userID, roomTestToken)
			je, ok := err.(*JoinError)
			if !ok {
				t.Fatalf("err = %v (%T), want JoinError", err, err)
			}
			if je.Code != protocol.ErrCodeInvalidArgument {
				t.Errorf("code = %s, want %s", je.Code, protocol.ErrCodeInvalidArgument)
			}
		})
	}
}

func TestConcurrentJoinsGetDistinctSeats(t *testing.T) {
	const maxPeers = 9
	reg := NewRegistry(maxPeers)
	layouts := make([]layout.Layout, maxPeers)
	errs := make([]error, maxPeers)
	var wg sync.WaitGroup
	for i := 0; i < maxPeers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, layouts[i], errs[i] = reg.Join("room-a", "user-"+strconv.Itoa(i), roomTestToken)
		}(i)
	}
	wg.Wait()
	seen := map[int]bool{}
	for i := range layouts {
		if errs[i] != nil {
			t.Errorf("user-%d: %v", i, errs[i])
			continue
		}
		s := testkit.SeatFromLayout(t, layouts[i])
		if seen[s] {
			t.Errorf("seat %d handed to more than one Member", s)
		}
		seen[s] = true
	}
	if len(seen) != maxPeers {
		t.Errorf("got %d distinct seats, want %d", len(seen), maxPeers)
	}
}

func TestPublishGateVerdicts(t *testing.T) {
	reg := NewRegistry(2)
	// room-a 还留有空座，未声明的用户被拒的理由是「未声明」而不是「满了」。
	// room-a keeps a spare Seat, so an undeclared user is rejected for being
	// undeclared rather than for capacity.
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	// room-b 已满，再来任何发布者都挤不进去。
	// room-b is full, so any further publisher could never fit.
	for _, user := range []string{"bob", "carol"} {
		if _, _, err := reg.Join("room-b", user, roomTestToken); err != nil {
			t.Fatal(err)
		}
	}

	// 已声明的 Member 发自己的流，满了也放行：他本来就持有 Seat。
	// A declared Member publishing their own stream is allowed, even at
	// capacity: they already hold a Seat.
	if verdict := reg.PublishGate("room-b", "bob"); verdict != "" {
		t.Errorf("declared Member verdict = %q, want an empty verdict", verdict)
	}
	// 未知的 Room、有空位房间里的未声明用户、已满的 Room，三者各拿一句非空裁
	// 决且互不相同：日志一行就能把三种区分开。
	// An unknown Room, an undeclared user in a Room with room to spare, and a
	// full Room each get a non-empty verdict, and they are distinct: a log
	// line tells the three apart.
	reasons := map[string]string{
		"unknown room":    reg.PublishGate("ghost", "alice"),
		"undeclared user": reg.PublishGate("room-a", "mallory"),
		"at capacity":     reg.PublishGate("room-b", "dave"),
	}
	seen := map[string]string{}
	for name, verdict := range reasons {
		if verdict == "" {
			t.Fatalf("%s verdict is empty, want a rejection reason", name)
		}
		if other, dup := seen[verdict]; dup {
			t.Errorf("%s shares its verdict %q with %s", name, verdict, other)
		}
		seen[verdict] = name
	}
}

func TestClearDropsEveryRoom(t *testing.T) {
	reg := NewRegistry(3)
	if _, _, err := reg.Join("room-a", "alice", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Join("room-b", "bob", roomTestToken); err != nil {
		t.Fatal(err)
	}
	if got := reg.Len(); got != 2 {
		t.Fatalf("registry holds %d rooms, want 2", got)
	}
	reg.Clear()
	if got := reg.Len(); got != 0 {
		t.Fatalf("registry holds %d rooms after Clear, want 0", got)
	}
}
