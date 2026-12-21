package room

import (
	"fmt"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// ShareSeatID 是整表绑定里保留的共享槽行标识。它不属于任何 Seat，也不进
// 座位名单；它只是在媒体面绑定表里给 Share Slot 那一对 m-line 一个名字。
// ShareSeatID is the reserved share-slot row id in the whole-table bind. It
// belongs to no Seat and never enters the seat list; it merely gives the
// Share Slot m-line pair a name in the media plane's bind table.
const ShareSeatID = "share"

// ShareStream 是一位 Member 的 Share Source 流名：user_id 加 .share。
// ShareStream is a Member's Share Source stream name: user_id plus .share.
func ShareStream(userID string) string { return userID + ".share" }

// IsShareStream 报告流名是否以 .share 结尾。user_id 的字符集不含点，所以
// 这个后缀不会与成员自己的上行流撞名。
// IsShareStream reports whether a stream name ends in .share. The user_id
// character set has no dot, so this suffix never collides with a Member's own
// uplink stream.
func IsShareStream(stream string) bool { return strings.HasSuffix(stream, ".share") }

// ShareTransition 是一次共享状态迁移的扇出计划：迁移后的 Room 快照，加上
// 每个持有传输的 Member 的整表绑定。调用方在锁外把绑定推到媒体面，再把快照
// 经 seat_update 推给客户端。
// ShareTransition is one share state transition's fan-out plan: the Room
// snapshot after the transition plus every Member holding a transport's
// whole-table bind. The caller pushes the binds to the media plane outside the
// locks and then delivers the snapshot via seat_update.
type ShareTransition struct {
	Snapshot *Snapshot
	Binds    []PlannedBind
	// StoppedRecording 非 nil 表示这次共享状态变化同时清掉了指向这路 Share
	// 的录制槽；调用方必须在删共享传输之前按它停录，并在 DeliverPreview 时把
	// 停录后的预览交给还在的 Host。
	// StoppedRecording is non-nil when this share transition also cleared a
	// recording slot pointing at this Share; the caller must stop that
	// recording before deleting the share transport and hand the preview to
	// the Host still present when DeliverPreview is set.
	StoppedRecording *StoppedRecording
}

// StoppedRecording 描述随一次共享状态变化一起清掉的录制槽：被录的共享者、
// 是否录的是 Share Source，以及停录后的预览是否交给仍在的 Host。
// StoppedRecording describes the recording slot cleared with a share change:
// the recorded sharer, whether it recorded the Share Source, and whether the
// preview after the stop is handed to the Host still present.
type StoppedRecording struct {
	UserID         string
	Share          bool
	DeliverPreview bool
}

// stopRecordingForShareEndLocked 在录制槽正指向 userID 的 Share Source 时清掉
// 它并报告调用方要停的那路录制；Host 还在时把预览交给他。调用方持有 r.mu。
// stopRecordingForShareEndLocked clears the recording slot when it points at
// userID's Share Source and reports the recording the caller must stop; the
// Host still present gets the preview. The caller holds r.mu.
func (r *Room) stopRecordingForShareEndLocked(userID string) *StoppedRecording {
	if !r.recordingShare || r.recordingUserID == "" || r.recordingUserID != userID {
		return nil
	}
	r.recordingUserID = ""
	r.recordingShare = false
	deliver := r.hostUserID != "" && r.members[r.hostUserID] != nil
	return &StoppedRecording{UserID: userID, Share: true, DeliverPreview: deliver}
}

// clearShareSlotLocked 清掉 userID 占着的共享槽：记录指向它的录制需要停，
// 清掉 Member 的共享传输凭据与槽位、就绪标志和代数。调用方须确认 userID 正是
// 当前共享者；不是时返回 nil 且不改任何状态。
// clearShareSlotLocked clears the share slot held by userID: it records the
// recording that must stop when pointing at it, and clears the Member's share
// transport credentials plus the slot, ready flag, and generation. The caller
// must have verified userID is the current sharer; otherwise it changes
// nothing and returns nil.
func (r *Room) clearShareSlotLocked(userID string) *StoppedRecording {
	if r.shareUserID == "" || r.shareUserID != userID {
		return nil
	}
	stopped := r.stopRecordingForShareEndLocked(userID)
	if m := r.members[userID]; m != nil {
		m.ShareTransportID = ""
		m.ShareToken = ""
	}
	r.shareUserID = ""
	r.shareResolved = false
	r.shareGen++
	return stopped
}

// shareTransitionLocked 在当前共享状态下为每个持有传输的 Member 构建整表
// 绑定。调用方已持有 r.mu。
// shareTransitionLocked builds every transport-holding Member's whole-table
// bind under the current share state. The caller holds r.mu.
func (r *Room) shareTransitionLocked() *ShareTransition {
	occupants := r.occupantsLocked()
	snap := r.snapshotLocked()
	binds := make([]PlannedBind, 0, len(r.members))
	for _, m := range r.membersBySeatLocked() {
		if m.TransportID == "" {
			continue
		}
		binds = append(binds, PlannedBind{
			UserID:      m.UserID,
			TransportID: m.TransportID,
			Seats:       BuildSeatTable(layout.Build(r.maxPeers, m.Seat), occupants, r.shareUserID, m.UserID),
		})
	}
	return &ShareTransition{Snapshot: snap, Binds: binds}
}

// ClaimShare 在 Room 锁下先占住唯一的共享槽并返回这一轮的代数。槽已被占
// （包括调用方自己重复开始）返回 SHARE_BUSY；Room 或 Member 不在返回
// INVALID_ARGUMENT。占槽在协商之前，所以后到的开始请求在槽上就被拒绝，
// 媒体面钩子也只放行占槽者的 .share 流。
// ClaimShare occupies the Room's single share slot under the Room lock and
// returns this claim's generation. A taken slot — including a repeat by the
// caller — answers SHARE_BUSY; a missing Room or Member answers
// INVALID_ARGUMENT. The slot is taken before negotiation, so a later start is
// refused on the slot and the media-plane hook lets only the claimer's .share
// stream publish.
func (reg *Registry) ClaimShare(roomID, userID string) (uint64, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return 0, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members[userID] == nil {
		return 0, &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("user %q is not in room %q", userID, roomID)}
	}
	if r.shareUserID != "" {
		return 0, &JoinError{Code: protocol.ErrCodeShareBusy, Reason: "the room already has a share"}
	}
	r.shareUserID = userID
	r.shareResolved = false
	r.shareGen++
	return r.shareGen, nil
}

// ReleaseShareClaim 把一次失败前占的槽放回，只有槽仍属于这一轮代数的调用
// 方时才生效：期间别人建立的共享不会被清掉。槽正指着这次占槽者的 Share
// Source 录制时一并清掉录制槽并通过返回的迁移报告要停录与预览；否则返回的
// 迁移只有清空后的快照。调用方不重绑时可以直接忽略返回值。
// ReleaseShareClaim puts back a slot claimed by a failed start, only when the
// slot still belongs to this generation's caller: a share someone else
// established in the meantime is never cleared. When the recording slot names
// this claimer's Share Source, it clears that slot too and the returned
// transition reports the stop and preview; otherwise the transition only
// carries the cleared snapshot. Callers that do not rebind may ignore the
// return value.
func (reg *Registry) ReleaseShareClaim(roomID, userID string, gen uint64) *ShareTransition {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shareUserID != userID || r.shareGen != gen {
		return nil
	}
	stopped := r.clearShareSlotLocked(userID)
	tr := r.shareTransitionLocked()
	tr.StoppedRecording = stopped
	return tr
}

// ShareOwned 报告这一轮占槽是否仍归 userID 所有。协商与绑定都在锁外飞行，
// 落地前用它复核，避免把已被停掉的共享重新写成成功。
// ShareOwned reports whether this claim's slot still belongs to userID.
// Negotiation and binding fly outside the lock, so a landing checks this to
// avoid writing a stopped share back as a success.
func (reg *Registry) ShareOwned(roomID, userID string, gen uint64) bool {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shareUserID == userID && r.shareGen == gen && r.members[userID] != nil
}

// ShareOwner 报告当前共享者与就绪标志；Room 不在时返回空与 false。
// ShareOwner reports the current sharer and resolved flag; an absent Room
// answers empty and false.
func (reg *Registry) ShareOwner(roomID string) (userID string, resolved bool, ok bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return "", false, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shareUserID, r.shareResolved, true
}

// CommitShare 在共享协商成功后把共享传输凭据记到 Member 上，并为每个持有
// 传输的 Member 生成带当前共享状态的整表绑定。槽已不归这次占槽者时返回
// false，不写任何东西。共享者自己的行保持空声明。
// CommitShare records the share transport credentials on the Member after a
// successful share negotiation and builds every transport-holding Member's
// whole-table bind under the active share state. When the slot no longer
// belongs to this claim it answers false and writes nothing. The sharer's own
// row stays an empty declaration.
func (reg *Registry) CommitShare(roomID, userID string, gen uint64, transportID, token string) (*ShareTransition, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil || r.shareUserID != userID || r.shareGen != gen {
		return nil, false
	}
	m.ShareTransportID = transportID
	m.ShareToken = token
	return r.shareTransitionLocked(), true
}

// EmptyShareTransition 返回当前 Room 的空共享整表重绑计划：只有共享槽此刻为空
// 时才成立，槽已属于别人的新共享时返回 false，避免把新共享的整表盖回空行。
// 离开或接管清空共享槽并递增代数后，在飞的旧开始回滚拿不到本轮代数的回滚
// 计划，但已经写过的旧共享行仍要靠这份计划重绑回空声明。
// EmptyShareTransition returns the current empty-share whole-table rebind plan,
// valid only while the share slot is empty; when the slot now belongs to
// another share it answers false so the new share's tables are never painted
// back to empty rows. After a leave or takeover clears the slot and advances
// its generation, an in-flight old start's rollback cannot get a plan for its
// own generation, yet tables it already wrote still need this plan to return
// to empty share declarations.
func (reg *Registry) EmptyShareTransition(roomID string) (*ShareTransition, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shareUserID != "" {
		return nil, false
	}
	return r.shareTransitionLocked(), true
}

// RollbackShareStartState 把一次已经协商过的开始窄回滚到占槽之前：仍归这次
// 占槽者时清掉槽、就绪标志与该 Member 的共享传输凭据，并返回空共享行的整表
// 重绑计划；另外报告回滚前共享就绪标志是否已经翻成 true，调用方据此决定要
// 不要把已经对外可见的共享状态清回去，而不是在读取标志与回滚之间留下竞态。
// 拓扑与会议传输不动；已经不属于这次占槽者时返回 nil/false，不碰并发期间
// 别人建立的共享。
// RollbackShareStartState narrows an already-negotiated start back to the
// pre-claim state: while the slot still belongs to this claim it clears the
// slot, the resolved flag, and that Member's share transport credentials, and
// returns the restore binds with an empty share row; it also reports whether
// the share-ready flag had already flipped to true before the rollback, so
// callers decide from that whether externally visible share state needs
// clearing instead of leaving a race between reading the flag and rolling
// back. Membership and meeting transports stay untouched; once the claim no
// longer owns the slot it answers nil/false and never touches a share someone
// else established meanwhile.
func (reg *Registry) RollbackShareStartState(roomID, userID string, gen uint64) (*ShareTransition, bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shareUserID != userID || r.shareGen != gen {
		return nil, false
	}
	wasResolved := r.shareResolved
	stopped := r.clearShareSlotLocked(userID)
	tr := r.shareTransitionLocked()
	tr.StoppedRecording = stopped
	return tr, wasResolved
}

// StopShare 结束 userID 自己发起的共享：清掉共享槽、就绪标志与该 Member 的
// 共享传输凭据，返回停后快照和空共享行的整表重绑计划，以及要删除的共享
// 传输凭据。不是当前共享者（包括没人共享）返回 NOT_SHARING，Room 或 Member
// 不在返回 INVALID_ARGUMENT。
// StopShare ends the share started by userID itself: clears the share slot,
// the resolved flag, and that Member's share transport credentials, and returns
// the post-stop snapshot with restore binds carrying an empty share row plus
// the share transport credentials to delete. A non-sharer, including a Room
// with no share, answers NOT_SHARING; a missing Room or Member answers
// INVALID_ARGUMENT.
func (reg *Registry) StopShare(roomID, userID string) (*ShareTransition, string, string, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	r := reg.rooms[roomID]
	if r == nil {
		return nil, "", "", &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("room %q is gone", roomID)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.members[userID]
	if m == nil {
		return nil, "", "", &JoinError{Code: protocol.ErrCodeInvalidArgument, Reason: fmt.Sprintf("user %q is not in room %q", userID, roomID)}
	}
	if r.shareUserID == "" || r.shareUserID != userID {
		return nil, "", "", &JoinError{Code: protocol.ErrCodeNotSharing, Reason: "user is not sharing"}
	}
	transportID, token := m.ShareTransportID, m.ShareToken
	stopped := r.clearShareSlotLocked(userID)
	tr := r.shareTransitionLocked()
	tr.StoppedRecording = stopped
	return tr, transportID, token, nil
}
