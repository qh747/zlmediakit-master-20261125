package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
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
	// Transport state retained by the join transaction once the answer is
	// delivered: later media-plane calls (table restoration on rollback, and
	// the leave path's deletion) need the id and delete token.
	TransportID string
	Token       string
	Resolved    bool // Seat Resolution: true once the Occupant's MediaSource has registered (hook-written; default false)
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

// Depose is the takeover counterpart of Leave: it keeps userID's Seat and
// declaration in the Room but clears the transport credentials, returning them
// to the caller for DELETE /index/api/delete_webrtc. The Seat and its
// declaration outlive the disconnect because the reconnecting Member is about
// to claim them again — a leave would free the Seat and the reconnect would
// become a new entry at the lowest free Seat instead of a takeover.
//
// It reports false when the Room or Member is gone, in which case there is
// nothing to depose and the caller stops.
func (reg *RoomRegistry) Depose(roomID, userID string) (transportID, token string, ok bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return "", "", false
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	m := room.members[userID]
	if m == nil {
		return "", "", false
	}
	transportID, token = m.TransportID, m.Token
	m.TransportID, m.Token = "", ""
	// The source is being destroyed, so the Seat is unresolved again until
	// the reconnecting Member's own source registers.
	m.Resolved = false
	return transportID, token, true
}

// IsMember reports whether the Room declares userID: the probe that decides
// whether a join is a takeover or a first entry.
func (reg *RoomRegistry) IsMember(roomID, userID string) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return false
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.members[userID] != nil
}

// SeatOf reports the Seat userID currently holds in roomID.
func (reg *RoomRegistry) SeatOf(roomID, userID string) (int, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return 0, false
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if m := room.members[userID]; m != nil {
		return m.Seat, true
	}
	return 0, false
}

// Leave removes userID from their Room, freeing their Seat immediately. The
// Room is destroyed when its last Member leaves. Leaving a Room or user that
// is not there is a no-op returning nil, so a repeated leave cannot free a
// Seat twice or delete a transport twice. The returned leaveEvent is the
// departure's fan-out plan: the deleted transport's credentials plus the
// post-leave Room state every fan-out is computed from.
func (reg *RoomRegistry) Leave(roomID, userID string) *leaveEvent {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	room := reg.rooms[roomID]
	if room == nil {
		return nil
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	me := room.members[userID]
	if me == nil {
		return nil
	}
	ev := &leaveEvent{
		transportID: me.TransportID,
		token:       me.Token,
		maxPeers:    room.maxPeers,
		seats:       make(map[int]seatState, len(room.members)),
	}
	delete(room.members, userID)
	for _, m := range room.membersBySeatLocked() {
		ev.seats[m.Seat] = seatState{userID: m.UserID, resolved: m.Resolved}
		ev.members = append(ev.members, memberState{userID: m.UserID, seat: m.Seat, transportID: m.TransportID})
	}
	if len(room.members) == 0 {
		delete(reg.rooms, roomID)
		ev.roomGone = true
	}
	return ev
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

// occupantsLocked maps each occupied Seat to its Occupant's user_id. The join
// transaction turns this into the per-Member whole-table declarations.
func (r *Room) occupantsLocked() map[int]string {
	occ := make(map[int]string, len(r.members))
	for _, m := range r.members {
		occ[m.Seat] = m.UserID
	}
	return occ
}

// membersBySeatLocked lists the Members in Seat order, which is the
// deterministic order the whole-table binds are issued in.
func (r *Room) membersBySeatLocked() []*Member {
	out := make([]*Member, 0, len(r.members))
	for _, m := range r.members {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seat < out[j].Seat })
	return out
}

// seatStatesLocked snapshots every occupied Seat for a seat_update fan-out.
// A freed Seat is simply absent, which buildSeatUpdate carries as a vacant
// row.
func (r *Room) seatStatesLocked() map[int]seatState {
	out := make(map[int]seatState, len(r.members))
	for _, m := range r.members {
		out[m.Seat] = seatState{userID: m.UserID, resolved: m.Resolved}
	}
	return out
}

// memberStatesLocked lists the Members' fan-out coordinates in Seat order.
func (r *Room) memberStatesLocked() []memberState {
	ms := r.membersBySeatLocked()
	out := make([]memberState, 0, len(ms))
	for _, m := range ms {
		out = append(out, memberState{userID: m.UserID, seat: m.Seat, transportID: m.TransportID})
	}
	return out
}

// roomSnapshot is one Room's post-transition state, the input every
// seat_update fan-out is computed from.
type roomSnapshot struct {
	maxPeers int
	seats    map[int]seatState
	members  []memberState
}

// RoomState returns the Room's current table state for a fan-out, or nil when
// the Room no longer exists. The snapshot is taken under the Room lock, so a
// fan-out never mixes two states.
func (reg *RoomRegistry) RoomState(roomID string) *roomSnapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return nil
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	return &roomSnapshot{
		maxPeers: room.maxPeers,
		seats:    room.seatStatesLocked(),
		members:  room.memberStatesLocked(),
	}
}

// SetResolution flips one Member's Seat Resolution state and returns the Room's
// post-transition snapshot when the state actually changed (nil when the
// event matched no Member, or flipped nothing). The fan-out is driven off the
// returned snapshot so the pushed table is exactly the state the flip
// produced.
func (reg *RoomRegistry) SetResolution(roomID, userID string, resolved bool) *roomSnapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return nil
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	m := room.members[userID]
	if m == nil || m.Resolved == resolved {
		return nil
	}
	m.Resolved = resolved
	return &roomSnapshot{
		maxPeers: room.maxPeers,
		seats:    room.seatStatesLocked(),
		members:  room.memberStatesLocked(),
	}
}

// plannedBind is one Member's whole Seat table in the bind plan.
type plannedBind struct {
	userID      string
	transportID string // empty for the newcomer: filled from the negotiation
	seats       []bindSeat
}

// joinPlan is what the join transaction needs from the Room: the newcomer's
// Layout and the whole-table bind plan for every bindable Member. It is the
// pre-join snapshot the rollback restores to.
type joinPlan struct {
	layout Layout
	binds  []plannedBind
}

// PlanJoin captures the bind plan for userID's entry transaction: the
// newcomer's own table first, then every existing Member holding a transport,
// in Seat order. Members that have not negotiated yet hold no transport and
// cannot be bound; their tables are pushed when their own transaction runs.
func (reg *RoomRegistry) PlanJoin(roomID, userID string) (*joinPlan, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	room := reg.rooms[roomID]
	if room == nil {
		return nil, &JoinError{Code: ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	me := room.members[userID]
	if me == nil {
		return nil, &JoinError{Code: ErrCodeInvalidArgument, Reason: fmt.Sprintf("user %q is not in room %q", userID, roomID)}
	}

	occupants := room.occupantsLocked()
	plan := &joinPlan{layout: buildLayout(room.maxPeers, me.Seat)}
	plan.binds = append(plan.binds, plannedBind{
		userID: userID,
		seats:  buildSeatTable(plan.layout, occupants),
	})
	for _, m := range room.membersBySeatLocked() {
		if m.UserID == userID || m.TransportID == "" {
			continue
		}
		plan.binds = append(plan.binds, plannedBind{
			userID:      m.UserID,
			transportID: m.TransportID,
			seats:       buildSeatTable(buildLayout(room.maxPeers, m.Seat), occupants),
		})
	}
	return plan, nil
}

// CommitTransport retains the negotiated transport credentials on the Member
// after every binding has succeeded.
func (reg *RoomRegistry) CommitTransport(roomID, userID, transportID, token string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[roomID]
	if room == nil {
		return
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if m := room.members[userID]; m != nil {
		m.TransportID = transportID
		m.Token = token
	}
}

// RollbackJoin restores the pre-join snapshot after a failed join
// transaction: the newcomer's Seat is freed (the Room is destroyed if they
// were its only Member), and the touched Members' whole-table declarations are
// recomputed from the restored state, ready to be re-pushed to the media
// plane. It is idempotent: the removal of an absent Member is a no-op and the
// declarations are whole-table, so partially applied tables are simply
// overwritten.
func (reg *RoomRegistry) RollbackJoin(roomID, userID string, touched []string) []plannedBind {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	room := reg.rooms[roomID]
	if room == nil {
		return nil
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	delete(room.members, userID)
	if len(room.members) == 0 {
		delete(reg.rooms, roomID)
		return nil
	}

	var restores []plannedBind
	for _, user := range touched {
		m := room.members[user]
		if m == nil || m.TransportID == "" {
			continue // left meanwhile, or never negotiated: nothing to restore
		}
		restores = append(restores, plannedBind{
			userID:      user,
			transportID: m.TransportID,
			seats:       buildSeatTable(buildLayout(room.maxPeers, m.Seat), room.occupantsLocked()),
		})
	}
	return restores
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
