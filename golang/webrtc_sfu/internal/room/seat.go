package room

import (
	"fmt"
	"strconv"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
)

// SeatState is one Seat's broadcast state: its Occupant's user id and the Seat
// Resolution flag. A vacant Seat reports empty and false.
type SeatState struct {
	UserID   string
	Resolved bool
}

// MemberState is one remaining Member's fan-out coordinates.
type MemberState struct {
	UserID      string
	Seat        int
	TransportID string // empty when the Member has not negotiated: nothing to bind
}

// LeaveEvent is one departure's fan-out plan, produced by the registry under
// its locks: the deleted transport's credentials plus the post-leave Snapshot
// every seat_update is built from.
type LeaveEvent struct {
	// TransportID and Token are the credentials retained at join for
	// DELETE /index/api/delete_webrtc. Both are empty when the Member never
	// negotiated: there is no transport to delete.
	TransportID string
	Token       string

	RoomGone bool // the departing Member was the Room's last
	// StopRecordUserID is the departed Member when they were the recording
	// target. The caller issues stopRecord for that uplink. Empty means this
	// departure does not stop a recording.
	StopRecordUserID string
	// Snapshot is the Room after this departure. HostUserID is empty when
	// the Room is gone: an empty Room has no Host. RecordingUserID is the
	// uplink still being recorded, empty when this departure stopped it.
	Snapshot
}

// BuildSeatTable turns a Member's Layout plus the Room's occupancy into the
// whole-table bind declaration: one row per downlink Seat of the Layout (every
// Seat but the Member's own), with the Occupant's user id as both rtp_id and
// stream, and an empty declaration for a vacant Seat. The service has no way
// to produce a wrong stream name: stream is always the user id.
func BuildSeatTable(l layout.Layout, occupants map[int]string) []media.BindSeat {
	rows := make(map[int]*media.BindSeat)
	order := make([]int, 0, len(l.Mids)/2)
	for _, m := range l.Mids {
		if m.SeatID == nil {
			continue
		}
		seat, err := strconv.Atoi(*m.SeatID)
		if err != nil {
			continue // layouts only carry decimal seat ids
		}
		row := rows[seat]
		if row == nil {
			row = &media.BindSeat{SeatID: *m.SeatID}
			if occupant := occupants[seat]; occupant != "" {
				row.RTPID = &occupant
				row.Stream = &occupant
			}
			rows[seat] = row
			order = append(order, seat)
		}
		switch m.Type {
		case layout.TypeVideo:
			row.VideoMid = m.Mid
		case layout.TypeAudio:
			row.AudioMid = m.Mid
		}
	}
	out := make([]media.BindSeat, 0, len(order))
	for _, seat := range order {
		out = append(out, *rows[seat])
	}
	return out
}

// OccupantsOf flattens Seat states into the occupancy map BuildSeatTable
// consumes. A freed Seat is absent, which BuildSeatTable carries as a cleared
// declaration rather than dropping the row.
func OccupantsOf(seats map[int]SeatState) map[int]string {
	out := make(map[int]string, len(seats))
	for k, st := range seats {
		out[k] = st.UserID
	}
	return out
}

// PublishGate is the on_sfu_join verdict for one (app, stream) pair: an empty
// verdict allows the publish, a non-empty one is the rejection reason. The
// stream name is the user id — the service never produces another. A publish
// is allowed exactly when its stream is the user id of a declared Member of
// that Room; anything else is rejected: an unknown Room, a user the Room never
// declared, or — when the Room has no Seat that could ever fit the publisher —
// a Room at capacity. The verdict is computed from Room state alone, so the
// gate answers fast and never touches the media plane.
func (reg *Registry) PublishGate(app, stream string) string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[app]
	if r == nil {
		return fmt.Sprintf("unknown room %q", app)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members[stream] != nil {
		return "" // the Room's declared Member publishing their own stream
	}
	if len(r.members) >= r.maxPeers {
		return fmt.Sprintf("room %q is at capacity", app)
	}
	return fmt.Sprintf("user %q is not a declared member of room %q", stream, app)
}

// Clear drops every Room: a media-plane restart destroyed every transport the
// Rooms were claiming.
func (reg *Registry) Clear() {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.rooms = make(map[string]*Room)
}

// Len reports how many Rooms the registry holds (tests assert it).
func (reg *Registry) Len() int {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return len(reg.rooms)
}

// RoomExists 报告这个房间此刻是否还在。最后一人离开会销毁房间，媒体面
// 重启清房会把整张表换掉；拿着房间所属之物的代码凭这个答案决定那件东
// 西要不要跟着作废。
// RoomExists reports whether this Room is still present right now. The
// last Member leaving destroys the Room, and a media-plane restart swaps
// the whole table out; code holding something that belongs to a Room uses
// this answer to decide whether that thing should die with it.
func (reg *Registry) RoomExists(roomID string) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	_, ok := reg.rooms[roomID]
	return ok
}

// MemberResolved reports one Member's Seat Resolution flag, and false when the
// Room or Member is gone. It exists so a caller can observe hook-driven state
// without reaching into the registry's locks.
func (reg *Registry) MemberResolved(roomID, userID string) (resolved, ok bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return false, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil {
		return false, false
	}
	return m.Resolved, true
}
