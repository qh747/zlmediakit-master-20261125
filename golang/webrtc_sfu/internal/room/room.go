// Package room owns the conference state: Rooms, Members, Seats, the Layout
// each Member is issued, and the Seat tables the media plane is bound to.
//
// It is pure state. Nothing here performs I/O: the media plane is driven by
// the caller from the plans and snapshots this package returns.
package room

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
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
	// audioMuted and videoMuted are the latest publish_state self-report.
	// nil means this Member has not reported yet. A missing report is not
	// "unmuted": recording refuses the target until both are present and false.
	audioMuted *bool
	videoMuted *bool
}

// Room is one conference: a pool of MaxPeers Seats numbered from 1. The last
// Member leaving destroys the Room (enforced by Registry).
type Room struct {
	id       string
	maxPeers int
	// password is the Room password, written once from the creating Member's
	// join token before the Room is published. It is not Member.Token: that
	// field is the media-plane delete token.
	password string

	// mu guards members, password, joinOrder, hostUserID, recordingUserID, and
	// each Member's publish_state flags. Lock order is always registry mu,
	// then room mu.
	mu      sync.Mutex
	members map[string]*Member // keyed by user_id
	// joinOrder is user_ids in the order they joined. Seat numbers are the
	// lowest free integer and are reused, so they are not this order.
	// Takeover does not append: the Member is already in the list.
	joinOrder []string
	// hostUserID is the Room's one Host. Empty when the Room has no Member.
	// Takeover keeps it, because Takeover does not remove the Member.
	hostUserID string
	// recordingUserID is the one uplink being recorded, or empty. Takeover
	// does not clear it: the Member stays in the Room.
	recordingUserID string
}

// Registry maps room_id to Room. The registry lock guards the map; each Room
// has its own lock for membership. Seat allocation and Layout generation
// happen under the room lock.
type Registry struct {
	mu       sync.Mutex
	rooms    map[string]*Room
	maxPeers int
}

// NewRegistry builds an empty registry; every Room it creates holds maxPeers
// Seats.
func NewRegistry(maxPeers int) *Registry {
	return &Registry{rooms: make(map[string]*Room), maxPeers: maxPeers}
}

// Join adds userID to the Room, creating the Room when it does not exist.
// The creating Member's token is stored as that Room's password. A later join
// of the same room_id, including one whose userID is already a Member, is
// compared against that password in constant time and rejected without
// touching membership when it does not match. Two creates of one new room_id
// share this lock, so the later one authenticates against the password the
// earlier one wrote. An empty roomID asks for a generated one, which is
// returned. The returned Layout is the Member's Uplink plus every Seat but
// their own.
//
// When userID is already a Member and the token matches, Join returns
// ErrCodeDuplicateUser and does not move the Seat. The signaling path turns
// that into takeover. A mismatched token is ErrCodeAuthFailed even when the
// user_id is already taken, so a wrong guess cannot tell "no such member"
// from "wrong password".
func (reg *Registry) Join(roomID, userID, token string) (string, layout.Layout, error) {
	if roomID != "" {
		if err := validateRoomID(roomID); err != nil {
			return "", layout.Layout{}, err
		}
	}
	if err := validateUserID(userID); err != nil {
		return "", layout.Layout{}, err
	}

	reg.mu.Lock()
	defer reg.mu.Unlock()

	id := roomID
	var r *Room
	if id != "" {
		r = reg.rooms[id]
	}
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if subtle.ConstantTimeCompare([]byte(r.password), []byte(token)) != 1 {
			return "", layout.Layout{}, &JoinError{
				Code:   protocol.ErrCodeAuthFailed,
				Reason: passwordMismatchReason,
			}
		}
		seat, err := r.joinLocked(userID)
		if err != nil {
			return "", layout.Layout{}, err
		}
		return id, layout.Build(r.maxPeers, seat), nil
	}

	if err := validateRoomPassword(token); err != nil {
		return "", layout.Layout{}, err
	}
	if id == "" {
		id = reg.generateRoomIDLocked()
	}
	r = &Room{
		id:       id,
		maxPeers: reg.maxPeers,
		password: token,
		members:  make(map[string]*Member),
	}
	reg.rooms[id] = r

	r.mu.Lock()
	defer r.mu.Unlock()
	seat, err := r.joinLocked(userID)
	if err != nil {
		// A brand-new Room has no Member yet, so this is a capacity refusal
		// that must not leave an empty Room behind.
		delete(reg.rooms, id)
		return "", layout.Layout{}, err
	}
	return id, layout.Build(r.maxPeers, seat), nil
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
func (reg *Registry) Depose(roomID, userID string) (transportID, token string, ok bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return "", "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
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

// SeatOf reports the Seat userID currently holds in roomID.
func (reg *Registry) SeatOf(roomID, userID string) (int, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.members[userID]; m != nil {
		return m.Seat, true
	}
	return 0, false
}

// Leave removes userID from their Room, freeing their Seat immediately. The
// Room is destroyed when its last Member leaves. Leaving a Room or user that
// is not there is a no-op returning nil, so a repeated leave cannot free a
// Seat twice or delete a transport twice. The returned LeaveEvent is the
// departure's fan-out plan: the deleted transport's credentials plus the
// post-leave Room state every fan-out is computed from.
func (reg *Registry) Leave(roomID, userID string) *LeaveEvent {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	me := r.members[userID]
	if me == nil {
		return nil
	}
	ev := &LeaveEvent{
		TransportID: me.TransportID,
		Token:       me.Token,
	}
	if r.removeMemberLocked(userID) {
		// The departed Member was the recording target. The caller stops
		// that uplink before deleting the transport: stopRecord looks the
		// source up, and deleting first can make the media plane say the
		// stream is already gone.
		ev.StopRecordUserID = userID
	}
	snap := r.snapshotLocked()
	if len(r.members) == 0 {
		delete(reg.rooms, roomID)
		ev.RoomGone = true
		snap.HostUserID = ""
		snap.RecordingUserID = ""
	}
	ev.Snapshot = *snap
	return ev
}

// TransferHost moves Host from callerID to targetID. The caller must be the
// current Host and the target must be a different Member still in the Room.
// The returned snapshot is what every client is then sent.
func (reg *Registry) TransferHost(roomID, callerID, targetID string) (*Snapshot, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.requireHostLocked(callerID, "only the Host can transfer Host"); err != nil {
		return nil, err
	}
	// 录制进行中不允许转主持。一场录制只有 Host 能停：转出去之后原 Host 只是
	// 普通 Member，可以径直离开，这场录制就没人管了。停录即解锁转让。
	//
	// No Host hand-off while a recording is active. Only the Host can stop
	// one: a former Host is an ordinary Member free to leave, which would
	// strand the recording with nobody in control. Stopping the recording
	// unlocks the transfer.
	if r.recordingUserID != "" {
		return nil, &JoinError{Code: protocol.ErrCodeTransferBlocked, Reason: "stop recording before transferring Host"}
	}
	if targetID == "" || targetID == callerID || r.members[targetID] == nil {
		return nil, &JoinError{
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: "transfer target must be another Member in the Room",
		}
	}
	r.hostUserID = targetID
	return r.snapshotLocked(), nil
}

// ReportPublishState stores the Member's latest mic/camera self-report. The
// caller is the session's own user id; a frame cannot report someone else.
func (reg *Registry) ReportPublishState(roomID, userID string, audioMuted, videoMuted bool) error {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil {
		return &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("user %q is not in room %q", userID, roomID)}
	}
	m.audioMuted = &audioMuted
	m.videoMuted = &videoMuted
	return nil
}

// BeginRecording reserves the Room's one recording slot for targetID when the
// caller is Host and the target can actually be recorded. The media call
// happens after this returns; Abort it with EndRecording if that call fails.
func (reg *Registry) BeginRecording(roomID, callerID, targetID string) (*Snapshot, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.requireHostLocked(callerID, "only the Host can record"); err != nil {
		return nil, err
	}
	if r.recordingUserID != "" {
		return nil, &JoinError{Code: protocol.ErrCodeRecordingBusy, Reason: "the Room already has a recording"}
	}
	target := r.members[targetID]
	if targetID == "" || target == nil {
		return nil, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: "record target must be a Member in the Room"}
	}
	if !target.Resolved {
		return nil, &JoinError{Code: protocol.ErrCodeRecordingGate, Reason: "the target Seat is not resolved"}
	}
	if target.audioMuted == nil || target.videoMuted == nil || *target.audioMuted || *target.videoMuted {
		return nil, &JoinError{Code: protocol.ErrCodeRecordingGate, Reason: "the target mic and camera must both be unmuted"}
	}
	r.recordingUserID = targetID
	return r.snapshotLocked(), nil
}

// RecordingTarget reports the active recording's user id. The caller must be
// Host. An idle Room is an invalid argument, not a silent success.
func (reg *Registry) RecordingTarget(roomID, callerID string) (string, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return "", &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.requireHostLocked(callerID, "only the Host can record"); err != nil {
		return "", err
	}
	if r.recordingUserID == "" {
		return "", &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: "the Room has no recording"}
	}
	return r.recordingUserID, nil
}

// EndRecording clears the slot when it still names targetID and returns the
// snapshot to broadcast. A nil snapshot means the Room is already gone.
func (reg *Registry) EndRecording(roomID, targetID string) *Snapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if targetID != "" && r.recordingUserID == targetID {
		r.recordingUserID = ""
	}
	return r.snapshotLocked()
}

// RecordingStillTarget 报告录制槽此刻是否仍然记在 targetID 名下；Room 已经
// 不在也算失配。record_start 的媒体调用在两把房间锁之外飞行，期间目标可能
// 已经离开：离开会清掉槽位、甚至带走整个 Room，而媒体面那边录制却真的开了
// 起来。调用方在 startRecord 落地后用这个复核，失配就立即停掉刚开的录。这
// 里只读不改：槽位此刻若已归另一场录制，那是别人的，不能动。
// RecordingStillTarget reports whether the recording slot still names targetID
// right now; a Room that is already gone counts as a mismatch too. The
// record_start media call flies outside both room locks, and the target can
// leave while it is in flight: the leave clears the slot or even takes the
// whole Room with it while the media plane has genuinely begun recording. The
// caller re-checks with this once startRecord lands and stops the recording it
// just started on a mismatch. Read-only on purpose: if the slot already belongs
// to another recording by then, that one is not ours to touch.
func (reg *Registry) RecordingStillTarget(roomID, targetID string) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recordingUserID == targetID
}

// RecordingBlocksLeave reports whether an explicit leave from userID must be
// refused. That is only the current Host, and only while a recording is active.
// A dropped socket does not consult this. The Member is already gone, so leave
// still removes them and passes Host to the next Member. The recording of
// someone else keeps running, and that next Host is the one who can stop it.
func (reg *Registry) RecordingBlocksLeave(roomID, userID string) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hostUserID == userID && r.members[userID] != nil && r.recordingUserID != ""
}

// MaxPeers reports the Seat count every Room in the registry holds.
func (reg *Registry) MaxPeers() int { return reg.maxPeers }

// requireHostLocked rejects a caller who is not the current Host. The caller
// holds r.mu.
func (r *Room) requireHostLocked(callerID, reason string) error {
	if r.members[callerID] == nil || r.hostUserID != callerID {
		return &JoinError{Code: protocol.ErrCodeNotHost, Reason: reason}
	}
	return nil
}

func (r *Room) joinLocked(userID string) (int, error) {
	// Duplicate before capacity: a Member reconnecting into a full Room is
	// takeover, not a refusal. The password was already checked by Join.
	if _, ok := r.members[userID]; ok {
		return 0, &JoinError{
			Code:   protocol.ErrCodeDuplicateUser,
			Reason: fmt.Sprintf("user %q is already in room %q", userID, r.id),
		}
	}
	if len(r.members) >= r.maxPeers {
		return 0, &JoinError{
			Code:   protocol.ErrCodeRoomFull,
			Reason: fmt.Sprintf("room %q is full at %d members", r.id, r.maxPeers),
		}
	}
	seat := r.lowestFreeSeatLocked()
	// The first Member of an empty Room is its Host. A later Member does not
	// move it; leave and transfer do.
	if len(r.members) == 0 {
		r.hostUserID = userID
	}
	r.members[userID] = &Member{UserID: userID, Seat: seat}
	r.joinOrder = append(r.joinOrder, userID)
	return seat, nil
}

// removeMemberLocked drops userID from membership and from the join order.
// If they were Host, Host passes to the next user_id still in joinOrder.
// An empty Room has no Host. Seat numbers are not consulted: a reused lower
// Seat belongs to whoever joined later, and that person does not jump the queue.
// It also reports whether that Member was the recording target. The slot is
// cleared when they were, so the caller can stopRecord that uplink.
func (r *Room) removeMemberLocked(userID string) (wasRecordingTarget bool) {
	if r.recordingUserID != "" && r.recordingUserID == userID {
		r.recordingUserID = ""
		wasRecordingTarget = true
	}
	delete(r.members, userID)
	kept := make([]string, 0, len(r.joinOrder))
	for _, id := range r.joinOrder {
		if id != userID {
			kept = append(kept, id)
		}
	}
	r.joinOrder = kept
	if len(r.members) == 0 {
		r.hostUserID = ""
		r.recordingUserID = ""
		return wasRecordingTarget
	}
	if _, still := r.members[r.hostUserID]; !still {
		if len(r.joinOrder) == 0 {
			r.hostUserID = ""
			return wasRecordingTarget
		}
		r.hostUserID = r.joinOrder[0]
	}
	return wasRecordingTarget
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
// A freed Seat is simply absent, which BuildSeatUpdate carries as a vacant
// row.
func (r *Room) seatStatesLocked() map[int]SeatState {
	out := make(map[int]SeatState, len(r.members))
	for _, m := range r.members {
		out[m.Seat] = SeatState{UserID: m.UserID, Resolved: m.Resolved}
	}
	return out
}

// memberStatesLocked lists the Members' fan-out coordinates in Seat order.
func (r *Room) memberStatesLocked() []MemberState {
	ms := r.membersBySeatLocked()
	out := make([]MemberState, 0, len(ms))
	for _, m := range ms {
		out = append(out, MemberState{UserID: m.UserID, Seat: m.Seat, TransportID: m.TransportID})
	}
	return out
}

// Snapshot is one Room's post-transition state, the input every seat_update
// fan-out is computed from.
type Snapshot struct {
	MaxPeers        int
	Seats           map[int]SeatState
	Members         []MemberState
	HostUserID      string
	RecordingUserID string
}

// snapshotLocked copies the Room's fan-out state. The caller holds r.mu.
func (r *Room) snapshotLocked() *Snapshot {
	return &Snapshot{
		MaxPeers:        r.maxPeers,
		Seats:           r.seatStatesLocked(),
		Members:         r.memberStatesLocked(),
		HostUserID:      r.hostUserID,
		RecordingUserID: r.recordingUserID,
	}
}

// RoomState returns the Room's current table state for a fan-out, or nil when
// the Room no longer exists. The snapshot is taken under the Room lock, so a
// fan-out never mixes two states.
func (reg *Registry) RoomState(roomID string) *Snapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}

// SetResolution flips one Member's Seat Resolution state and returns the Room's
// post-transition snapshot when the state actually changed (nil when the
// event matched no Member, or flipped nothing). The fan-out is driven off the
// returned snapshot so the pushed table is exactly the state the flip
// produced.
func (reg *Registry) SetResolution(roomID, userID string, resolved bool) *Snapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil || m.Resolved == resolved {
		return nil
	}
	m.Resolved = resolved
	return r.snapshotLocked()
}

// PlannedBind is one Member's whole Seat table in the bind plan.
type PlannedBind struct {
	UserID      string
	TransportID string // empty for the newcomer: filled from the negotiation
	Seats       []media.BindSeat
}

// JoinPlan is what the join transaction needs from the Room: the newcomer's
// Layout and the whole-table bind plan for every bindable Member. It is the
// pre-join snapshot the rollback restores to.
type JoinPlan struct {
	Layout layout.Layout
	Binds  []PlannedBind
}

// PlanJoin captures the bind plan for userID's entry transaction: the
// newcomer's own table first, then every existing Member holding a transport,
// in Seat order. Members that have not negotiated yet hold no transport and
// cannot be bound; their tables are pushed when their own transaction runs.
func (reg *Registry) PlanJoin(roomID, userID string) (*JoinPlan, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	r := reg.rooms[roomID]
	if r == nil {
		return nil, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	me := r.members[userID]
	if me == nil {
		return nil, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("user %q is not in room %q", userID, roomID)}
	}

	occupants := r.occupantsLocked()
	plan := &JoinPlan{Layout: layout.Build(r.maxPeers, me.Seat)}
	plan.Binds = append(plan.Binds, PlannedBind{
		UserID: userID,
		Seats:  BuildSeatTable(plan.Layout, occupants),
	})
	for _, m := range r.membersBySeatLocked() {
		if m.UserID == userID || m.TransportID == "" {
			continue
		}
		plan.Binds = append(plan.Binds, PlannedBind{
			UserID:      m.UserID,
			TransportID: m.TransportID,
			Seats:       BuildSeatTable(layout.Build(r.maxPeers, m.Seat), occupants),
		})
	}
	return plan, nil
}

// CommitTransport retains the negotiated transport credentials on the Member
// after every binding has succeeded.
func (reg *Registry) CommitTransport(roomID, userID, transportID, token string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.members[userID]; m != nil {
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
func (reg *Registry) RollbackJoin(roomID, userID string, touched []string) []PlannedBind {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.members[userID]; ok {
		// Same departure rules as Leave: a rolled-back Host passes to the
		// next Member still in join order, and the last Member clears Host
		// by destroying the Room.
		r.removeMemberLocked(userID)
		if len(r.members) == 0 {
			delete(reg.rooms, roomID)
			return nil
		}
	}

	occupants := r.occupantsLocked()
	out := make([]PlannedBind, 0, len(touched))
	for _, id := range touched {
		m := r.members[id]
		if m == nil || m.TransportID == "" {
			continue
		}
		out = append(out, PlannedBind{
			UserID:      m.UserID,
			TransportID: m.TransportID,
			Seats:       BuildSeatTable(layout.Build(r.maxPeers, m.Seat), occupants),
		})
	}
	return out
}

func (reg *Registry) generateRoomIDLocked() string {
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

// IDPattern is the permitted character set for room_id and user_id: letters,
// digits, '-' and '_' only, so they stay valid URL path segments (and valid
// directory names if recording is ever enabled).
//
// The Room password does not use this pattern. '-' and '_' are legal in ids
// and forbidden in passwords.
var IDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const (
	minRoomPasswordLen = 4
	maxRoomPasswordLen = 32
	// passwordMismatchReason is the only reason a token that does not match an
	// existing Room gets. Wrong, missing, and out-of-charset tokens share it.
	passwordMismatchReason = "room password is missing or incorrect"
	passwordFormatReason   = "room password must be 4-32 letters or digits"
)

// validateRoomPassword rejects a token that must not be stored as a new Room's
// password. An existing Room does not use this: any non-match is
// passwordMismatchReason, including tokens this function would reject.
func validateRoomPassword(token string) error {
	if validRoomPassword(token) {
		return nil
	}
	return &JoinError{
		Code:   protocol.ErrCodeInvalidArgument,
		Reason: passwordFormatReason,
	}
}

func validRoomPassword(token string) bool {
	if len(token) < minRoomPasswordLen || len(token) > maxRoomPasswordLen {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= 'A' && c <= 'Z':
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

func validateRoomID(roomID string) error {
	if strings.Contains(roomID, "/") {
		return &JoinError{
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room_id %q must not contain '/'", roomID),
		}
	}
	if !IDPattern.MatchString(roomID) {
		return &JoinError{
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room_id %q may only contain letters, digits, '-' and '_'", roomID),
		}
	}
	return nil
}

func validateUserID(userID string) error {
	if userID == "" {
		return &JoinError{
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: "user_id is required",
		}
	}
	if !IDPattern.MatchString(userID) {
		return &JoinError{
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("user_id %q may only contain letters, digits, '-' and '_'", userID),
		}
	}
	return nil
}
