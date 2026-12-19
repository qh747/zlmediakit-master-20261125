package room

import (
	"fmt"
	"strconv"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
)

// SeatState 是一个 Seat 的广播状态：Occupant 的 user id 加 Seat 解析标志。
// 空座位报告空串与 false。
// SeatState is one Seat's broadcast state: its Occupant's user id and the Seat
// Resolution flag. A vacant Seat reports empty and false.
type SeatState struct {
	UserID   string
	Resolved bool
}

// MemberState 是留下的一个 Member 的扇出坐标。
// MemberState is one remaining Member's fan-out coordinates.
type MemberState struct {
	UserID string
	Seat   int
	// Member 还没协商时为空：没有可绑定的东西。
	// empty when the Member has not negotiated: nothing to bind.
	TransportID string
}

// LeaveEvent 是一次离开的扇出计划，由 registry 在锁内产出：被删传输的凭据，
// 加上所有 seat_update 据此构建的离开后 Snapshot。
// LeaveEvent is one departure's fan-out plan, produced by the registry under
// its locks: the deleted transport's credentials plus the post-leave Snapshot
// every seat_update is built from.
type LeaveEvent struct {
	// TransportID 与 Token 是入会时留下的凭据，供 DELETE
	// /index/api/delete_webrtc 使用。Member 从未协商过则两者皆空：没有传输
	// 可删。
	// TransportID and Token are the credentials retained at join for
	// DELETE /index/api/delete_webrtc. Both are empty when the Member never
	// negotiated: there is no transport to delete.
	TransportID string
	Token       string
	// ShareTransportID 与 ShareToken 是离开者占着共享槽时那条共享传输的
	// 凭据，同样交给 DELETE /index/api/delete_webrtc；从来没协商出共享传输
	// 或离开者不是共享者时为空。
	// ShareTransportID and ShareToken are the credentials of the share
	// transport when the leaver held the share slot, also handed to
	// DELETE /index/api/delete_webrtc; empty when no share transport was
	// negotiated or the leaver was not the sharer.
	ShareTransportID string
	ShareToken       string

	// 离开的是 Room 里最后一人。
	// the departing Member was the Room's last.
	RoomGone bool
	// StopRecordUserID 是这次离开要停掉的那路录制目标。离开者是被录的人，或
	// 离开者是正在录制的 Host 时都要停。为空表示这次离开不停止录制。
	// StopRecordUserID is the recording target this departure must stop. That
	// happens when the leaver is the recorded target, or when the leaver is
	// the Host of an active recording. Empty means this departure does not
	// stop one.
	StopRecordUserID string
	// StopRecordShare 表示 StopRecordUserID 那条录制指向 Share Source，流名是
	// <StopRecordUserID>.share；否则是目标的 Uplink。
	// StopRecordShare marks StopRecordUserID as recording the Share Source
	// (stream <StopRecordUserID>.share); otherwise it is the target's Uplink.
	StopRecordShare bool
	// DeliverRecordPreview 为真时，把停录后的预览交给还在的 Host。Host 自己
	// 离开时为假：录制结束，文件不交给下一位。
	// DeliverRecordPreview is set when the preview after the stop goes to the
	// Host who is still in the Room. It is false when the Host themselves
	// left: the recording ends and the file is not handed to the next Host.
	DeliverRecordPreview bool
	// Snapshot 是离开后的 Room。Room 没了 HostUserID 为空：空房没有 Host。
	// RecordingUserID 是仍在录的那条上行流（Uplink），本次离开停掉录制时
	// 为空。
	// Snapshot is the Room after this departure. HostUserID is empty when
	// the Room is gone: an empty Room has no Host. RecordingUserID is the
	// uplink still being recorded, empty when this departure stopped it.
	Snapshot
}

// BuildSeatTable 把 Member 的 Layout 加 Room 的占用表变成整表绑定声明：
// Layout 的每个下行 Seat（除 Member 自己的座位）一行，Occupant 的 user id
// 同时作 rtp_id 与 stream，空座位给一条空声明；末尾另加一行保留的
// seat_id:"share"，对应 Layout 尾部的 Share Slot。有共享且查看者不是共享
// 者时，这一行声明 <shareUserID>.share 流；无共享或查看者就是共享者本人
// 时它是空声明，所以共享者的观看连接不订阅自己的源。本服务不产生别的流名。
// BuildSeatTable turns a Member's Layout plus the Room's occupancy into the
// whole-table bind declaration: one row per downlink Seat of the Layout (every
// Seat but the Member's own), with the Occupant's user id as both rtp_id and
// stream, and an empty declaration for a vacant Seat. A reserved row with
// seat_id "share" is appended for the Layout's tail Share Slot. When a share is
// active and the viewer is not its sharer, that row declares the
// <shareUserID>.share stream; with no share, or when the viewer is the sharer,
// it is an empty declaration, so the sharer's viewing connection never
// subscribes to their own source. The service produces no other stream name.
func BuildSeatTable(l layout.Layout, occupants map[int]string, shareUserID, viewerUserID string) []media.BindSeat {
	rows := make(map[int]*media.BindSeat)
	order := make([]int, 0, len(l.Mids)/2)
	shareVideoMid := ""
	shareAudioMid := ""
	for _, m := range l.Mids {
		if m.SeatID == nil {
			if m.Kind == layout.KindShare {
				switch m.Type {
				case layout.TypeVideo:
					shareVideoMid = m.Mid
				case layout.TypeAudio:
					shareAudioMid = m.Mid
				}
			}
			continue
		}
		seat, err := strconv.Atoi(*m.SeatID)
		if err != nil {
			// Layout 里的 seat id 只可能是十进制数。
			// layouts only carry decimal seat ids.
			continue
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
	out := make([]media.BindSeat, 0, len(order)+1)
	for _, seat := range order {
		out = append(out, *rows[seat])
	}
	// Layout 尾部有一对 Share Slot，它不属于任何 Seat 却也要占一行绑定声明，
	// 所以这里保留 seat_id:"share" 的行；它不是 Seat，不进座位名单。有共享
	// 时，非共享者的这一行声明当前共享者的 .share 流；共享者自己的行和无
	// 共享时都是空声明（rtp_id 与 stream 为 null），媒体面拿到一条不接源的
	// 声明，整张表的形状保持不变。
	// The Layout ends with a Share Slot pair that belongs to no Seat yet still
	// needs a row in the bind declaration, so a reserved row with seat_id
	// "share" is kept here; it is not a Seat and never enters the seat list.
	// With an active share, a non-sharer's row declares the current sharer's
	// .share stream; the sharer's own row and a Room with no share are empty
	// declarations (rtp_id and stream null), so the media plane receives a
	// declaration that binds no source and the table shape stays fixed.
	shareRow := media.BindSeat{
		SeatID:   ShareSeatID,
		VideoMid: shareVideoMid,
		AudioMid: shareAudioMid,
	}
	if shareUserID != "" && viewerUserID != shareUserID {
		stream := ShareStream(shareUserID)
		shareRow.RTPID = &stream
		shareRow.Stream = &stream
	}
	out = append(out, shareRow)
	return out
}

// OccupantsOf 把 Seat 状态摊平成 BuildSeatTable 要的占用表。释放的 Seat
// 直接缺席，BuildSeatTable 把缺席表达成清空声明而不是删掉那一行。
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

// PublishGate 给一对 (app, stream) 出 on_room_join 的裁决：空串放行发布，非空
// 即拒绝理由。发布当且仅当流名是 Room 里一位已声明 Member 自己的 user id，
// 或当前占着共享槽的那位 Member 的 <userId>.share；其余一律拒绝：Room 不
// 存在、Room 从未声明过的用户、不是当前共享者的 .share，或——Room 连一个可
// 能容纳发布者的 Seat 都没有时——已满的 Room。user id 字符集不含点，所以
// .share 冒充不了任何 Member。裁决只按 Room 状态计算，回答快，不碰媒体面。
// PublishGate is the on_room_join verdict for one (app, stream) pair: an empty
// verdict allows the publish, a non-empty one is the rejection reason. A
// publish is allowed exactly when the stream is the user id of a declared
// Member of that Room, or the <userId>.share of the Member currently occupying
// the share slot; anything else is rejected: an unknown Room, a user the Room
// never declared, a .share that is not the current sharer's, or — when the
// Room has no Seat that could ever fit the publisher — a Room at capacity. The
// user id character set has no dot, so a .share cannot impersonate any Member.
// The verdict is computed from Room state alone, so the gate answers fast and
// never touches the media plane.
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
		// Room 声明过的 Member 在发自己的流，放行。
		// the Room's declared Member publishing their own stream.
		return ""
	}
	if IsShareStream(stream) {
		// 占槽者必须仍然是这间房的 Member：离开后残留的槽不能继续放行一个
		// 不在房里的 user_id。
		// The slot holder must still be a Member of the Room: a stale slot
		// after departure cannot keep allowing a user_id who is no longer here.
		if r.shareUserID != "" && r.members[r.shareUserID] != nil && stream == ShareStream(r.shareUserID) {
			// 当前占着共享槽的 Member 在发自己的共享源，放行。
			// the Member currently holding the share slot publishing their
			// own share source.
			return ""
		}
		return fmt.Sprintf("stream %q is not the active share of room %q", stream, app)
	}
	if len(r.members) >= r.maxPeers {
		return fmt.Sprintf("room %q is at capacity", app)
	}
	return fmt.Sprintf("user %q is not a declared member of room %q", stream, app)
}

// Clear 丢弃所有 Room：媒体面重启销毁了 Room 们占用的全部传输。
// Clear drops every Room: a media-plane restart destroyed every transport the
// Rooms were claiming.
func (reg *Registry) Clear() {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.rooms = make(map[string]*Room)
}

// Len 报告 registry 里的 Room 数（测试断言用）。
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

// MemberResolved 报告一个 Member 的 Seat 解析标志；Room 或 Member 不在时
// 返回 false。它的存在让调用方不必伸手进 registry 的锁就能看到 hook 驱动
// 的状态。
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
