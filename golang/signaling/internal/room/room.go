// Package room 持有会议的全部状态：Room、Member、Seat、发给每个 Member 的
// Layout，以及媒体面绑定的 Seat 表。
//
// 这里只有纯状态，没有任何 I/O：媒体面由调用方拿本包返回的计划与快照去驱动。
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

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// JoinError 是带线上错误码的拒绝。
// JoinError is a rejection carrying its wire error code.
type JoinError struct {
	Code   string
	Reason string
}

func (e *JoinError) Error() string {
	return e.Code + ": " + e.Reason
}

// Member 是一名参会者：Room 里的一个 user_id，至多占一个 Seat。
// Member is one conference participant: a user_id in a Room holding at most
// one Seat.
type Member struct {
	UserID string
	Seat   int
	// answer 递出后入会事务留下的传输状态：后续的媒体面调用（回滚时的整表
	// 恢复、离开路径的删除）需要这个 id 与删除 token。
	// Transport state retained by the join transaction once the answer is
	// delivered: later media-plane calls (table restoration on rollback, and
	// the leave path's deletion) need the id and delete token.
	TransportID string
	Token       string
	// Seat 解析状态：Occupant 的 MediaSource 注册后为 true（由 hook 写入，
	// 默认 false）。
	// Seat Resolution: true once the Occupant's MediaSource has registered
	// (hook-written; default false).
	Resolved bool
	// audioMuted 与 videoMuted 是最近一次 publish_state 自报。nil 表示这个
	// Member 还没报过。缺报不等于「没静音」：两值都在且都是 false 之前，
	// 录制拒绝该目标。
	// audioMuted and videoMuted are the latest publish_state self-report.
	// nil means this Member has not reported yet. A missing report is not
	// "unmuted": recording refuses the target until both are present and false.
	audioMuted *bool
	videoMuted *bool
	// ShareTransportID 与 ShareToken 是共享连接协商后留下的凭据：共享传输
	// 与会议传输分开，停止共享时按它们删除。
	// ShareTransportID and ShareToken are the credentials retained after the
	// share connection negotiates: the share transport is separate from the
	// meeting transport and stopped shares are deleted with them.
	ShareTransportID string
	ShareToken       string
}

// Room 是一场会议：从 1 编号的 MaxPeers 个 Seat。最后一个 Member 离开时
// Room 被销毁（由 Registry 保证）。
// Room is one conference: a pool of MaxPeers Seats numbered from 1. The last
// Member leaving destroys the Room (enforced by Registry).
type Room struct {
	id       string
	maxPeers int
	// password 是 Room 口令，Room 发布前由建房 Member 的 join token 一次性写
	// 入。它不是 Member.Token：那个字段是媒体面的删除 token。
	// password is the Room password, written once from the creating Member's
	// join token before the Room is published. It is not Member.Token: that
	// field is the media-plane delete token.
	password string

	// mu 守着 members、password、joinOrder、hostUserID、recordingUserID、共享槽
	// 与各 Member 的 publish_state 标志。加锁顺序永远是先 registry mu 后 room mu。
	// mu guards members, password, joinOrder, hostUserID, recordingUserID, the
	// share slot, and each Member's publish_state flags. Lock order is always
	// registry mu, then room mu.
	mu sync.Mutex
	// members 按 user_id 索引。
	// keyed by user_id.
	members map[string]*Member
	// joinOrder 是按入会顺序排列的 user_id。Seat 号取最低空闲整数且会被复用，
	// 所以不是这个顺序。Takeover 不追加：Member 本来就在列表里。
	// joinOrder is user_ids in the order they joined. Seat numbers are the
	// lowest free integer and are reused, so they are not this order.
	// Takeover does not append: the Member is already in the list.
	joinOrder []string
	// hostUserID 是 Room 里唯一的 Host。Room 没有 Member 时为空。Takeover 不
	// 动它，因为 Takeover 不移除 Member。
	// hostUserID is the Room's one Host. Empty when the Room has no Member.
	// Takeover keeps it, because Takeover does not remove the Member.
	hostUserID string
	// recordingUserID 是正在录的那一路的目标：Uplink 是 Member 的 user_id，
	// recordingShare 为真时是 Share Source 的共享者 user_id（流名 .share 后缀）。
	// 空表示没在录。Takeover 不清它：Member 还留在 Room 里。Host 离开会清掉它，
	// 录制不交给下一位。
	// recordingUserID is the target of the one active recording: a Member's
	// user_id for an Uplink, or the sharer's user_id when recordingShare is
	// true (stream name has the .share suffix). Empty means nothing is being
	// recorded. Takeover does not clear it: the Member stays in the Room. The
	// Host leaving clears it, and the recording is not handed to the next Host.
	recordingUserID string
	// recordingShare 表示录制槽指向的是当前 Share Source 而不是目标的 Uplink。
	// recordingShare marks the recording slot as targeting the active Share
	// Source rather than the target's Uplink.
	recordingShare bool
	// shareUserID 是当前占着唯一共享槽的 Member，空表示没有共享。
	// shareResolved 是 Share Source 是否已登记（流事件驱动）。shareGen 在共享
	// 槽每次变化时递增，用来让锁外飞行的协商与绑定识别过期的那一次开始。
	// shareUserID is the Member currently occupying the single share slot,
	// empty when no share is active. shareResolved is whether the Share Source
	// has registered (driven by stream events). shareGen increments on every
	// share-slot change so in-flight negotiation and binding outside the locks
	// can recognize a stale start.
	shareUserID   string
	shareResolved bool
	shareGen      uint64
}

// Registry 把 room_id 映到 Room。registry 的锁守映射本身；每个 Room 有自己
// 的成员锁。Seat 分配与 Layout 生成都在 room 锁下进行。
// Registry maps room_id to Room. The registry lock guards the map; each Room
// has its own lock for membership. Seat allocation and Layout generation
// happen under the room lock.
type Registry struct {
	mu       sync.Mutex
	rooms    map[string]*Room
	maxPeers int
}

// NewRegistry 建一个空 registry；它建出的每个 Room 都有 maxPeers 个 Seat。
// NewRegistry builds an empty registry; every Room it creates holds maxPeers
// Seats.
func NewRegistry(maxPeers int) *Registry {
	return &Registry{rooms: make(map[string]*Room), maxPeers: maxPeers}
}

// Join 把 userID 加进 Room，Room 不存在就先建。建房 Member 的 token 存为该
// Room 的口令。之后对同一 room_id 的任何 join——包括 user_id 已是 Member 的
// 那种——都以恒定时间与该口令比对，不符即拒绝且不碰成员表。同一个新
// room_id 的两次建房共享这把锁，后来者按先来者写入的口令验证。roomID 为空
// 表示要一个生成的 id，生成结果随返回值给出。返回的 Layout 是该 Member 的
// Uplink 加上除自己以外的全部 Seat。
//
// userID 已是 Member 且口令相符时，Join 返回 ErrCodeDuplicateUser 且不动
// Seat，信令路径把它转成接管。口令不符即使 user_id 已被占用也是
// ErrCodeAuthFailed：乱猜的人区分不出「没这个成员」和「口令不对」。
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
		// 全新的 Room 还没有 Member，这个失败只能是容量拒绝，不能把空 Room
		// 留在注册表里。
		// A brand-new Room has no Member yet, so this is a capacity refusal
		// that must not leave an empty Room behind.
		delete(reg.rooms, id)
		return "", layout.Layout{}, err
	}
	return id, layout.Build(r.maxPeers, seat), nil
}

// DeposeResult 是接管没收的凭据：会议传输，加上（若被接管者当时占着共享槽）
// 共享传输的 id 与删除 token、清空后的整表重绑计划与需要停掉的共享录制。
// 任何一项为空都表示没有那条传输可删。
// DeposeResult is the credentials a takeover takes: the meeting transport plus,
// when the deposed Member held the share slot, the share transport's id and
// delete token, the whole-table rebind plan for the cleared state, and the
// share recording that must stop. An empty pair means that transport does not
// exist.
type DeposeResult struct {
	TransportID      string
	Token            string
	ShareTransportID string
	ShareToken       string
	// ShareCleared 表示被接管者原先占着共享槽，槽与录制槽已在这里清掉；
	// ShareTransition 是清空后的快照与剩余有传输 Member 的空共享整表重绑计划。
	// ShareCleared reports the deposed Member held the share slot and the slot
	// and recording slot were cleared here; ShareTransition carries the cleared
	// snapshot and the empty-share whole-table rebind plan for the remaining
	// Members holding transports.
	ShareCleared    bool
	ShareTransition *ShareTransition
	// StoppedRecording 非 nil 表示被接管者占着共享槽且录制槽正指向这路 Share：
	// 槽与录制一起清掉了，调用方要先停录，并在 Host 还在时把预览交给他（Host
	// 自身被接管也算 Host 还在，由新连接收下）。
	// StoppedRecording is non-nil when the deposed Member held the share slot
	// and the recording slot pointed at that Share: both were cleared, and the
	// caller must stop the recording first and hand the preview to the Host
	// still present (a deposed Host still counts as present and receives it on
	// the new connection).
	StoppedRecording *StoppedRecording
}

// DeposeWithShare 是 Leave 在接管路径上的对应物：userID 的 Seat 与声明留在
// Room 里，但传输凭据清空并交回调用方去做 DELETE /index/api/delete_webrtc。
// 若被接管者正占着共享槽，共享槽、就绪标志与共享传输凭据也一起清空，交回调用
// 方删除上一条共享传输，并带出空共享整表重绑计划；旧代数随槽清空作废。Seat
// 与声明比断线活得久，因为重连的 Member 马上要认领它们——按 leave 处理会把
// Seat 释放掉，重连就成了最低空闲位上的全新入会，而不是接管。
//
// Room 或 Member 已经不在时返回 false：没有可顶替的东西，调用方就此停下。
// DeposeWithShare is the takeover counterpart of Leave: it keeps userID's Seat
// and declaration in the Room but clears the transport credentials, returning
// them to the caller for DELETE /index/api/delete_webrtc. If the deposed Member
// holds the share slot, the slot, the share-ready flag, and the share transport
// credentials are cleared too, returning the previous share transport for the
// caller to delete along with the empty-share whole-table rebind plan;
// clearing the slot retires the old share generation. The Seat and its
// declaration outlive the disconnect because the reconnecting Member is about
// to claim them again — a leave would free the Seat and the reconnect would
// become a new entry at the lowest free Seat instead of a takeover.
//
// It reports false when the Room or Member is gone, in which case there is
// nothing to depose and the caller stops.
func (reg *Registry) DeposeWithShare(roomID, userID string) (DeposeResult, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return DeposeResult{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil {
		return DeposeResult{}, false
	}
	res := DeposeResult{
		TransportID:      m.TransportID,
		Token:            m.Token,
		ShareTransportID: m.ShareTransportID,
		ShareToken:       m.ShareToken,
	}
	m.TransportID, m.Token = "", ""
	m.ShareTransportID, m.ShareToken = "", ""
	// 源正在销毁，Seat 重新变回未解析，直到重连 Member 自己的源注册上来。
	// The source is being destroyed, so the Seat is unresolved again until
	// the reconnecting Member's own source registers.
	m.Resolved = false
	// 共享槽随被接管者一起消失，旧代数作废：上一条连接迟到的开始或停止不能
	// 清掉新连接之后建立的新共享。清空后立刻生成本轮剩余成员的整表重绑计划。
	// The share slot goes with the deposed Member and the old generation is
	// retired, so a late start or stop from the previous connection cannot
	// clear a share the new connection establishes later. The cleared state's
	// rebind plan for the remaining Members is built immediately.
	if r.shareUserID == userID {
		res.StoppedRecording = r.clearShareSlotLocked(userID)
		res.ShareCleared = true
		tr := r.shareTransitionLocked()
		tr.StoppedRecording = res.StoppedRecording
		res.ShareTransition = tr
	}
	return res, true
}

// SeatOf 报告 userID 此刻在 roomID 里坐的 Seat。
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

// Leave 把 userID 从 Room 里移除，Seat 立即释放。最后一个 Member 离开时
// Room 销毁。离开一个不存在的 Room 或不存在的用户是返回 nil 的空操作，
// 所以重复 leave 不会把 Seat 释放两次、把传输删两次。返回的 LeaveEvent 是
// 这次离开的扇出计划：被删传输的凭据，加上所有扇出都据此计算的离开后
// Room 状态。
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
	if r.shareUserID == userID {
		ev.ShareTransportID = me.ShareTransportID
		ev.ShareToken = me.ShareToken
	}
	// 离开的人是被录的人，或是正在录制的 Host；录制槽也可以正指向 Share
	// Source。调用方要先停那条流再删传输：stopRecord 要按源查找，先删的话
	// 媒体面会说流已经没了。这里把会议与共享两条凭据都带出去，让调用方按
	// 同一顺序先停录、再删传输。
	// The leaver is the recorded Member, or the Host of an active recording;
	// the recording slot may also point at a Share Source. The caller stops
	// that stream before deleting the transport: stopRecord looks the source
	// up, and deleting first can make the media plane say the stream is
	// already gone. Both credential pairs are carried out so the caller can
	// finish in that order: stop recording first, then delete the transports.
	ev.StopRecordUserID, ev.StopRecordShare, ev.DeliverRecordPreview = r.removeMemberLocked(userID)
	snap := r.snapshotLocked()
	if len(r.members) == 0 {
		delete(reg.rooms, roomID)
		ev.RoomGone = true
		snap.HostUserID = ""
		snap.RecordingUserID = ""
		snap.ShareUserID = ""
		snap.ShareResolved = false
	}
	ev.Snapshot = *snap
	return ev
}

// TransferHost 把 Host 从 callerID 移交给 targetID。调用方必须是现任 Host，
// 目标必须是还在 Room 里的另一位 Member。返回的快照随后发给每个客户端。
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

	// 录制进行中不允许转主持。停录和「录制中不能离开」都挂在现任 Host 上：
	// 转出去之后这两件事变成新 Host 的，原 Host 可以离开。拒绝是为了不在录制
	// 中途把停录交给另一个人。停录即解锁转让。
	//
	// No Host hand-off while a recording is active. Stopping the recording and
	// the leave block both sit on the current Host: after a hand-off both
	// belong to the new Host, and the former Host may leave. The refusal keeps
	// that decision from moving to someone else mid-recording. Stopping the
	// recording unlocks the transfer.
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

// ReportPublishState 存 Member 最新的麦克风/摄像头自报。调用方就是本连接的
// user id；一帧不能替别人上报。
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

// BeginRecording 在调用方是 Host 且目标确实可录时，把 Room 唯一的录制槽预
// 留给目标。share 为真时目标固定为当前共享者并要求 Share Source 已就绪，
// 不检查共享者的麦、摄像头或 Seat 解析；否则目标必须是 Member、Seat 已解析
// 且最近自报里麦和摄像头都开着。媒体面调用在返回之后才发生；那次调用失败就
// 用 EndRecording 撤销预留。
// BeginRecording reserves the Room's one recording slot for the target when the
// caller is Host and the target can actually be recorded. With share true the
// target is the current sharer and requires the Share Source to be resolved,
// without checking the sharer's mic, camera, or Seat resolution; otherwise the
// target must be a Member with a resolved Seat and both mic and camera unmuted.
// The media call happens after this returns; Abort it with EndRecording if that
// call fails.
func (reg *Registry) BeginRecording(roomID, callerID, targetID string, share bool) (*Snapshot, error) {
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

	if share {
		if r.shareUserID == "" || !r.shareResolved {
			return nil, &JoinError{Code: protocol.ErrCodeRecordingGate, Reason: "the Share Source is not ready"}
		}
		r.recordingUserID = r.shareUserID
		r.recordingShare = true
		return r.snapshotLocked(), nil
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
	r.recordingShare = false
	return r.snapshotLocked(), nil
}

// RecordingTarget 报告当前录制目标：目标 user_id 与是否录的是 Share Source。
// 调用方必须是 Host。没在录的 Room 是参数错误，不是悄悄成功。
// RecordingTarget reports the active recording's target: the target user_id
// and whether it records the Share Source. The caller must be Host. An idle
// Room is an invalid argument, not a silent success.
func (reg *Registry) RecordingTarget(roomID, callerID string) (string, bool, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return "", false, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.requireHostLocked(callerID, "only the Host can record"); err != nil {
		return "", false, err
	}
	if r.recordingUserID == "" {
		return "", false, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: "the Room has no recording"}
	}
	return r.recordingUserID, r.recordingShare, nil
}

// EndRecording 在槽位仍记在 targetID 名下且种类相同时清掉它，返回用于扇出的
// 快照。快照为 nil 表示 Room 已经不在。
// EndRecording clears the slot when it still names targetID with the same kind
// and returns the snapshot to broadcast. A nil snapshot means the Room is
// already gone.
func (reg *Registry) EndRecording(roomID, targetID string, share bool) *Snapshot {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if targetID != "" && r.recordingUserID == targetID && r.recordingShare == share {
		r.recordingUserID = ""
		r.recordingShare = false
	}
	return r.snapshotLocked()
}

// RecordingStillTarget 报告录制槽此刻是否仍然记在 targetID 名下且种类相同；
// Room 已经不在也算失配。record_start 的媒体调用在两把房间锁之外飞行，期间
// 目标可能已经离开：离开会清掉槽位、甚至带走整个 Room，而媒体面那边录制却真的
// 开了起来。调用方在 startRecord 落地后用这个复核，失配就立即停掉刚开的录。这
// 里只读不改：槽位此刻若已归另一场录制，那是别人的，不能动。
// RecordingStillTarget reports whether the recording slot still names targetID
// with the same kind right now; a Room that is already gone counts as a
// mismatch too. The record_start media call flies outside both room locks, and
// the target can leave while it is in flight: the leave clears the slot or even
// takes the whole Room with it while the media plane has genuinely begun
// recording. The caller re-checks with this once startRecord lands and stops
// the recording it just started on a mismatch. Read-only on purpose: if the
// slot already belongs to another recording by then, that one is not ours to
// touch.
func (reg *Registry) RecordingStillTarget(roomID, targetID string, share bool) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recordingUserID == targetID && r.recordingShare == share
}

// RecordingBlocksLeave 报告 userID 的显式离开是否必须拒绝。只有现任 Host、
// 且仅当录制进行中才成立。断线不走这个判断：Member 已经不在了，leave 照样
// 移除他、停掉进行中的录制，再把 Host 交给下一位。录制不跟着走。
// RecordingBlocksLeave reports whether an explicit leave from userID must be
// refused. That is only the current Host, and only while a recording is active.
// A dropped socket does not consult this. The Member is already gone, so leave
// still removes them, stops the recording in progress, and passes Host to the
// next Member. The recording does not go with it.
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

// MaxPeers 报告 registry 里每个 Room 的 Seat 数。
// MaxPeers reports the Seat count every Room in the registry holds.
func (reg *Registry) MaxPeers() int { return reg.maxPeers }

// requireHostLocked 拒绝不是现任 Host 的调用方。调用方已持有 r.mu。
// requireHostLocked rejects a caller who is not the current Host. The caller
// holds r.mu.
func (r *Room) requireHostLocked(callerID, reason string) error {
	if r.members[callerID] == nil || r.hostUserID != callerID {
		return &JoinError{Code: protocol.ErrCodeNotHost, Reason: reason}
	}
	return nil
}

func (r *Room) joinLocked(userID string) (int, error) {
	// 先查重复再查容量：Member 重连进一个满房是接管，不是拒绝。口令 Join 已
	// 经查过了。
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
	// 空房的第一个 Member 就是 Host。后来者不动它；leave 与转让才动。
	// The first Member of an empty Room is its Host. A later Member does not
	// move it; leave and transfer do.
	if len(r.members) == 0 {
		r.hostUserID = userID
	}
	r.members[userID] = &Member{UserID: userID, Seat: seat}
	r.joinOrder = append(r.joinOrder, userID)
	return seat, nil
}

// removeMemberLocked 把 userID 从成员表和 join 顺序里都删掉。若他原是
// Host，Host 移交给 joinOrder 里仍在的下一位。空房没有 Host。这里不看
// Seat 号：复用出来的更小 Seat 属于后入会的人，他不能插队。离开者是被录的
// 人，或是正在录制的 Host 时，槽位就地清空，并返回要 stopRecord 的 user id。
// 预览只在 Host 还在时交给他。离开者若正占着共享槽，槽、就绪标志与该 Member
// 的共享传输凭据一并清空，旧代数作废，空出来的槽可被别人重新开始。
// removeMemberLocked drops userID from membership and from the join order.
// If they were Host, Host passes to the next user_id still in joinOrder.
// An empty Room has no Host. Seat numbers are not consulted: a reused lower
// Seat belongs to whoever joined later, and that person does not jump the queue.
// When the leaver is the recorded Member, or the Host of an active recording,
// the slot is cleared and the returned user id is the one to stopRecord.
// The preview is delivered only while the Host is still here. When the leaver
// holds the share slot, the slot, ready flag, and the Member's share transport
// credentials are cleared too, the old generation is retired, and the freed
// slot can be claimed again.
func (r *Room) removeMemberLocked(userID string) (stopRecordUserID string, stopRecordShare, deliverPreview bool) {
	if r.recordingUserID != "" && (r.hostUserID == userID || r.recordingUserID == userID) {
		stopRecordUserID = r.recordingUserID
		stopRecordShare = r.recordingShare
		r.recordingUserID = ""
		r.recordingShare = false
		deliverPreview = r.hostUserID != userID
	}
	if r.shareUserID == userID {
		_ = r.clearShareSlotLocked(userID)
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
		r.recordingShare = false
		return stopRecordUserID, stopRecordShare, deliverPreview
	}
	if _, still := r.members[r.hostUserID]; !still {
		if len(r.joinOrder) == 0 {
			r.hostUserID = ""
			return stopRecordUserID, stopRecordShare, deliverPreview
		}
		r.hostUserID = r.joinOrder[0]
	}
	return stopRecordUserID, stopRecordShare, deliverPreview
}

// lowestFreeSeatLocked 挑最低的空闲 Seat，让离开者释放的 Seat 先于任何更大
// 号的被复用。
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
	// 走不到这里：joinLocked 在 max_peers 处先拒绝了。
	// Unreachable: joinLocked rejects at max_peers first.
	return 0
}

// occupantsLocked 把每个有人的 Seat 映到其 Occupant 的 user_id。入会事务据此
// 生成每个 Member 的整表声明。
// occupantsLocked maps each occupied Seat to its Occupant's user_id. The join
// transaction turns this into the per-Member whole-table declarations.
func (r *Room) occupantsLocked() map[int]string {
	occ := make(map[int]string, len(r.members))
	for _, m := range r.members {
		occ[m.Seat] = m.UserID
	}
	return occ
}

// membersBySeatLocked 按 Seat 顺序列出 Member，整表绑定就按这个确定顺序发出。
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

// seatStatesLocked 为 seat_update 扇出快照下每个有人的 Seat。释放的 Seat
// 直接缺席，BuildSeatUpdate 把缺席表达成空座行。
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

// memberStatesLocked 按 Seat 顺序列出 Member 的扇出坐标。
// memberStatesLocked lists the Members' fan-out coordinates in Seat order.
func (r *Room) memberStatesLocked() []MemberState {
	ms := r.membersBySeatLocked()
	out := make([]MemberState, 0, len(ms))
	for _, m := range ms {
		out = append(out, MemberState{UserID: m.UserID, Seat: m.Seat, TransportID: m.TransportID})
	}
	return out
}

// Snapshot 是一次状态迁移后 Room 的状态，所有 seat_update 扇出都拿它当输入。
// Snapshot is one Room's post-transition state, the input every seat_update
// fan-out is computed from.
type Snapshot struct {
	MaxPeers        int
	Seats           map[int]SeatState
	Members         []MemberState
	HostUserID      string
	RecordingUserID string
	// RecordingShare 表示录制槽指向当前 Share Source。
	// RecordingShare marks the recording slot as targeting the active Share
	// Source.
	RecordingShare bool
	ShareUserID    string
	ShareResolved  bool
}

// snapshotLocked 拷贝 Room 的扇出状态。调用方已持有 r.mu。
// snapshotLocked copies the Room's fan-out state. The caller holds r.mu.
func (r *Room) snapshotLocked() *Snapshot {
	return &Snapshot{
		MaxPeers:        r.maxPeers,
		Seats:           r.seatStatesLocked(),
		Members:         r.memberStatesLocked(),
		HostUserID:      r.hostUserID,
		RecordingUserID: r.recordingUserID,
		RecordingShare:  r.recordingShare,
		ShareUserID:     r.shareUserID,
		ShareResolved:   r.shareResolved,
	}
}

// RoomState 返回 Room 当前的表状态供扇出用；Room 已不存在时返回 nil。快照
// 在 Room 锁下取，一次扇出不会混到两个状态。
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

// SetResolution 翻转一个 Member 的 Seat 解析状态，状态确实变化时返回迁移后
// 的 Room 快照（事件没匹配到 Member、或没翻动任何东西时返回 nil）。扇出以
// 返回的快照驱动，推出去的表恰好是这次翻转产生的状态。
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
	// 流名以 .share 结尾时，这是 Share Source 的注册/注销事件：只翻共享
	// 就绪标志，不碰该 Member 的 Seat 解析状态。只有当前共享者的 .share
	// 能翻，旧共享迟到的注销事件不会污染新共享。
	// When the stream name ends in .share this is a Share Source
	// register/deregister event: only the share-ready flag flips and the
	// Member's Seat Resolution is untouched. Only the current sharer's .share
	// can flip it, so a late deregistration from an old share cannot pollute a
	// new one.
	if IsShareStream(userID) {
		sharer := strings.TrimSuffix(userID, ".share")
		if r.shareUserID == "" || r.shareUserID != sharer || r.members[sharer] == nil || r.shareResolved == resolved {
			return nil
		}
		r.shareResolved = resolved
		return r.snapshotLocked()
	}
	m := r.members[userID]
	if m == nil || m.Resolved == resolved {
		return nil
	}
	m.Resolved = resolved
	return r.snapshotLocked()
}

// PlannedBind 是绑定计划里一个 Member 的整张 Seat 表。
// PlannedBind is one Member's whole Seat table in the bind plan.
type PlannedBind struct {
	UserID string
	// 新来者的为空：从协商结果里填。
	// empty for the newcomer: filled from the negotiation.
	TransportID string
	Seats       []media.BindSeat
}

// JoinPlan 是入会事务从 Room 需要的东西：新来者的 Layout，加上每个可绑定
// Member 的整表绑定计划。它就是回滚时要还原的入会前快照。
// JoinPlan is what the join transaction needs from the Room: the newcomer's
// Layout and the whole-table bind plan for every bindable Member. It is the
// pre-join snapshot the rollback restores to.
type JoinPlan struct {
	Layout layout.Layout
	Binds  []PlannedBind
}

// PlanJoin 抓取 userID 入会事务的绑定计划：先新来者自己的表，再按 Seat 顺序
// 列出每个持有传输的既有 Member。还没协商的 Member 没有传输、不可绑定；他们
// 的表等自己的事务跑时再推。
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
		Seats:  BuildSeatTable(plan.Layout, occupants, r.shareUserID, userID),
	})
	for _, m := range r.membersBySeatLocked() {
		if m.UserID == userID || m.TransportID == "" {
			continue
		}
		plan.Binds = append(plan.Binds, PlannedBind{
			UserID:      m.UserID,
			TransportID: m.TransportID,
			Seats:       BuildSeatTable(layout.Build(r.maxPeers, m.Seat), occupants, r.shareUserID, m.UserID),
		})
	}
	return plan, nil
}

// CommitTransport 在全部绑定成功后，把协商出的传输凭据记到 Member 上。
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

// RollbackJoin 在入会事务失败后还原入会前快照：新来者的 Seat 释放（若他是
// 唯一的 Member，Room 一并销毁），被触碰过的 Member 的整表声明按还原后的
// 状态重算，随时可以重推给媒体面。操作幂等：移除不存在的 Member 是空操作，
// 声明是整表的，部分生效的表直接被覆盖。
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
		// 离开规则与 Leave 相同：被回滚的 Host 移交给 join 顺序里仍在的下
		// 一位；最后一个 Member 走 Room 销毁、Host 清空。
		// Same departure rules as Leave: a rolled-back Host passes to the
		// next Member still in join order, and the last Member clears Host
		// by destroying the Room.
		_, _, _ = r.removeMemberLocked(userID)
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
			Seats:       BuildSeatTable(layout.Build(r.maxPeers, m.Seat), occupants, r.shareUserID, m.UserID),
		})
	}
	return out
}

func (reg *Registry) generateRoomIDLocked() string {
	for {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			// 受支持的平台上 crypto/rand 从不失败。
			// crypto/rand never fails on supported platforms.
			panic(fmt.Sprintf("crypto/rand failed: %v", err))
		}
		id := "room-" + hex.EncodeToString(b[:])
		if _, ok := reg.rooms[id]; !ok {
			return id
		}
	}
}

// IDPattern 是 room_id 与 user_id 允许的字符集：字母、数字、'-' 与 '_'，
// 保证它们始终是合法的 URL 路径段，也是录制目录名使用的字符集。
//
// Room 口令不用这个模式。'-' 与 '_' 在 id 里合法，在口令里被禁止。
// IDPattern is the permitted character set for room_id and user_id: letters,
// digits, '-' and '_' only, so they stay valid URL path segments and the
// character set recording directory names use.
//
// The Room password does not use this pattern. '-' and '_' are legal in ids
// and forbidden in passwords.
var IDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const (
	minRoomPasswordLen = 4
	maxRoomPasswordLen = 32
	// passwordMismatchReason 是与既有 Room 口令不符的 token 能拿到的唯一
	// reason。写错、缺失、字符越界共用它。
	// passwordMismatchReason is the only reason a token that does not match an
	// existing Room gets. Wrong, missing, and out-of-charset tokens share it.
	passwordMismatchReason = "room password is missing or incorrect"
	passwordFormatReason   = "room password must be 4-32 letters or digits"
)

// validateRoomPassword 拒绝不允许存成新 Room 口令的 token。已有 Room 不走
// 这里：任何不匹配都是 passwordMismatchReason，包括本函数会拒绝的那些。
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
