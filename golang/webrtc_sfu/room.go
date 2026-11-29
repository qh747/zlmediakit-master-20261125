package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Error codes carried in join_reject and error messages. The strings are wire
// contract: they are stable once chosen (design doc section 6.3).
const (
	// ErrCodeRoomFull rejects a join beyond max_peers.
	ErrCodeRoomFull = "ROOM_FULL"
	// ErrCodeDuplicateUser rejects a join whose user_id already exists in the
	// Room. Ticket 08 replaces this branch with Takeover.
	ErrCodeDuplicateUser = "DUPLICATE_USER"
	// ErrCodeInvalidArgument rejects a malformed join (bad room_id/user_id).
	// It extends the design doc's code table, which has no invalid-argument
	// entry.
	ErrCodeInvalidArgument = "INVALID_ARGUMENT"
	// ErrCodeBadLayout rejects an offer whose m-line count or mid set differs
	// from the Member's Layout. The media plane is never called.
	ErrCodeBadLayout = "BAD_LAYOUT"
	// ErrCodeBadDirection rejects an offer whose per-m-line direction differs
	// from the Member's Layout. The media plane is never called.
	ErrCodeBadDirection = "BAD_DIRECTION"
	// ErrCodeZLMError reports a media-plane failure in the join transaction
	// (negotiation, binding, or a structurally wrong answer). The reason
	// carries the media plane's message when there is one.
	ErrCodeZLMError = "ZLM_ERROR"
)

// JoinError is a rejection carrying its wire error code.
type JoinError struct {
	Code   string
	Reason string
}

func (e *JoinError) Error() string {
	return e.Code + ": " + e.Reason
}

// Member is one conference participant: a user_id in a Room holding at most
// one Seat.
type Member struct {
	UserID string
	Seat   int
	// Transport state (id, delete token) arrives with the negotiation path.
}

// Room is one conference: a pool of maxPeers Seats numbered from 1. The last
// Member leaving destroys the Room (enforced by RoomRegistry).
type Room struct {
	id       string
	maxPeers int

	// mu guards members. Lock order is always registry mu, then room mu.
	mu      sync.Mutex
	members map[string]*Member // keyed by user_id
}

// RoomRegistry maps room_id to Room. The registry lock guards the map; each
// Room has its own lock for membership. Seat allocation and Layout generation
// happen under the room lock.
type RoomRegistry struct {
	mu       sync.Mutex
	rooms    map[string]*Room
	maxPeers int
}

func newRoomRegistry(maxPeers int) *RoomRegistry {
	return &RoomRegistry{rooms: make(map[string]*Room), maxPeers: maxPeers}
}

// Join adds userID to the Room, creating the Room when it does not exist. An
// empty roomID asks for a generated one, which is returned. The returned
// Layout is the Member's Uplink plus every Seat but their own. A rejected join
// leaves the Room untouched.
func (reg *RoomRegistry) Join(roomID, userID string) (string, Layout, error) {
	if roomID != "" {
		if err := validateRoomID(roomID); err != nil {
			return "", Layout{}, err
		}
	}
	if err := validateUserID(userID); err != nil {
		return "", Layout{}, err
	}

	reg.mu.Lock()
	defer reg.mu.Unlock()

	id := roomID
	if id == "" {
		id = reg.generateRoomIDLocked()
	}
	room := reg.rooms[id]
	if room == nil {
		room = &Room{id: id, maxPeers: reg.maxPeers, members: make(map[string]*Member)}
		reg.rooms[id] = room
	}

	room.mu.Lock()
	defer room.mu.Unlock()
	seat, err := room.joinLocked(userID)
	if err != nil {
		return "", Layout{}, err
	}
	return id, buildLayout(room.maxPeers, seat), nil
}

// Leave removes userID from their Room, freeing their Seat immediately. The
// Room is destroyed when its last Member leaves. Leaving a Room or user that
// is not there is a no-op, so a repeated leave cannot free a Seat twice.
func (reg *RoomRegistry) Leave(roomID, userID string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	room := reg.rooms[roomID]
	if room == nil {
		return
	}
	room.mu.Lock()
	delete(room.members, userID)
	empty := len(room.members) == 0
	room.mu.Unlock()
	if empty {
		delete(reg.rooms, roomID)
	}
}

func (r *Room) joinLocked(userID string) (int, error) {
	if len(r.members) >= r.maxPeers {
		return 0, &JoinError{
			Code:   ErrCodeRoomFull,
			Reason: fmt.Sprintf("room %q is full at %d members", r.id, r.maxPeers),
		}
	}
	if _, ok := r.members[userID]; ok {
		return 0, &JoinError{
			Code:   ErrCodeDuplicateUser,
			Reason: fmt.Sprintf("user %q is already in room %q", userID, r.id),
		}
	}
	seat := r.lowestFreeSeatLocked()
	r.members[userID] = &Member{UserID: userID, Seat: seat}
	return seat, nil
}

// lowestFreeSeatLocked picks the lowest free Seat, so that a Seat released by
// a departing Member is reused before any higher-numbered one.
func (r *Room) lowestFreeSeatLocked() int {
	occupied := make(map[int]bool, len(r.members))
	for _, m := range r.members {
		occupied[m.Seat] = true
	}
	for seat := 1; seat <= r.maxPeers; seat++ {
		if !occupied[seat] {
			return seat
		}
	}
	// Unreachable: joinLocked rejects at max_peers first.
	return 0
}

func (reg *RoomRegistry) generateRoomIDLocked() string {
	for {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			// crypto/rand never fails on supported platforms.
			panic(fmt.Sprintf("crypto/rand failed: %v", err))
		}
		id := "room-" + hex.EncodeToString(b[:])
		if _, ok := reg.rooms[id]; !ok {
			return id
		}
	}
}

// idPattern is the permitted character set for room_id and user_id: letters,
// digits, '-' and '_' only, so they stay valid URL path segments (and valid
// directory names if recording is ever enabled).
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func validateRoomID(roomID string) error {
	if strings.Contains(roomID, "/") {
		return &JoinError{
			Code:   ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room_id %q must not contain '/'", roomID),
		}
	}
	if !idPattern.MatchString(roomID) {
		return &JoinError{
			Code:   ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room_id %q may only contain letters, digits, '-' and '_'", roomID),
		}
	}
	return nil
}

func validateUserID(userID string) error {
	if userID == "" {
		return &JoinError{
			Code:   ErrCodeInvalidArgument,
			Reason: "user_id is required",
		}
	}
	if !idPattern.MatchString(userID) {
		return &JoinError{
			Code:   ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("user_id %q may only contain letters, digits, '-' and '_'", userID),
		}
	}
	return nil
}
