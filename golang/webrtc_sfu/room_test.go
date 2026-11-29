package main

import (
	"regexp"
	"strconv"
	"sync"
	"testing"
)

// joinRoom performs one registry operation and reports the Member's Seat as
// revealed by the hole in their Layout, plus the error code when rejected.
type roomStep struct {
	kind     string // "join" or "leave"
	user     string
	wantSeat int    // for a successful join; 0 skips the check
	wantErr  string // expected error code; empty means success
}

func runRoomSteps(t *testing.T, maxPeers int, steps []roomStep) {
	t.Helper()
	reg := newRoomRegistry(maxPeers)
	const roomID = "room-a"
	for i, s := range steps {
		switch s.kind {
		case "join":
			_, layout, err := reg.Join(roomID, s.user)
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
				if got := seatFromLayout(t, layout); got != s.wantSeat {
					t.Fatalf("step %d (%s %s): seat = %d, want %d (mids %v)", i, s.kind, s.user, got, s.wantSeat, layout.Mids)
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
				{kind: "join", user: "carol", wantErr: ErrCodeRoomFull},
				// The rejected join consumed nothing: one leave frees
				// exactly one seat, and the room is full again at two.
				{kind: "join", user: "carol", wantErr: ErrCodeRoomFull},
				{kind: "leave", user: "alice"},
				{kind: "join", user: "carol", wantSeat: 1},
				{kind: "join", user: "dave", wantErr: ErrCodeRoomFull},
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
				{kind: "join", user: "alice", wantErr: ErrCodeDuplicateUser},
				{kind: "join", user: "bob", wantSeat: 2},
			},
		},
		{
			name:     "occupancy is irrelevant to the layout slot",
			maxPeers: 3,
			steps: []roomStep{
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
	reg := newRoomRegistry(3)
	_, alice, err := reg.Join("room-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(alice.Mids); got != 6 {
		t.Fatalf("alice got %d mids, want 6", got)
	}
	mids := midSet(alice)
	// Seat 3 is unoccupied but keeps its Slot pair (6, 7) in alice's Layout.
	if !mids["6"] || !mids["7"] {
		t.Errorf("empty seat 3 slot missing from alice's layout: %v", alice.Mids)
	}
	// alice's own Slot pair (2, 3) is a hole.
	if mids["2"] || mids["3"] {
		t.Errorf("own seat 1 leaked into alice's layout: %v", alice.Mids)
	}
}

func TestJoinGeneratesRoomID(t *testing.T) {
	reg := newRoomRegistry(3)
	generated := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	id1, layout1, err := reg.Join("", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !generated.MatchString(id1) {
		t.Errorf("generated room_id %q violates the permitted character set", id1)
	}
	if got := seatFromLayout(t, layout1); got != 1 {
		t.Errorf("alice seat = %d, want 1", got)
	}

	// A second room-less join gets its own generated room, not alice's.
	id2, _, err := reg.Join("", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if id2 == id1 {
		t.Errorf("two generated room ids collided: %q", id1)
	}

	// The returned id addresses the generated room.
	_, layout3, err := reg.Join(id1, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if got := seatFromLayout(t, layout3); got != 2 {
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
			reg := newRoomRegistry(3)
			_, _, err := reg.Join(c.roomID, c.userID)
			je, ok := err.(*JoinError)
			if !ok {
				t.Fatalf("err = %v (%T), want JoinError", err, err)
			}
			if je.Code != ErrCodeInvalidArgument {
				t.Errorf("code = %s, want %s", je.Code, ErrCodeInvalidArgument)
			}
		})
	}
}

func TestConcurrentJoinsGetDistinctSeats(t *testing.T) {
	const maxPeers = 9
	reg := newRoomRegistry(maxPeers)
	layouts := make([]Layout, maxPeers)
	errs := make([]error, maxPeers)
	var wg sync.WaitGroup
	for i := 0; i < maxPeers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, layouts[i], errs[i] = reg.Join("room-a", "user-"+strconv.Itoa(i))
		}(i)
	}
	wg.Wait()
	seen := map[int]bool{}
	for i := range layouts {
		if errs[i] != nil {
			t.Errorf("user-%d: %v", i, errs[i])
			continue
		}
		s := seatFromLayout(t, layouts[i])
		if seen[s] {
			t.Errorf("seat %d handed to more than one Member", s)
		}
		seen[s] = true
	}
	if len(seen) != maxPeers {
		t.Errorf("got %d distinct seats, want %d", len(seen), maxPeers)
	}
}
