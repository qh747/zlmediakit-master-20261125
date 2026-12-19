// Package protocol 是客户端与信令服务之间的线上契约：WebSocket 的方法名、
// 双向消息的信封，以及拒绝时携带的错误码。
//
// 这里没有任何行为。单独成包是为了让信令服务和会说这套协议的测试引用同一批
// 名字，而彼此不产生依赖。
// Package protocol is the wire contract between a client and the Signaling
// Service: the WebSocket method names, the message envelopes both directions
// use, and the error codes a rejection carries.
//
// Nothing here has behaviour. Keeping it separate is what lets the Signaling
// Service and the tests that speak the protocol talk about the same names
// without either depending on the other.
package protocol

import "github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"

// WebSocket 方法名。每个方向的每帧都靠自己的 "method" 字段表明身份。
// WebSocket method names. Every inbound and outbound frame names itself in its
// "method" field.
const (
	MethodJoin         = "join"
	MethodOffer        = "offer"
	MethodLeave        = "leave"
	MethodTransferHost = "transfer_host"
	// MethodPublishState 是 Member 最新的麦克风/摄像头自报状态。DataChannel 的
	// 状态帧永远不会进到本进程，也没有新增 DataChannel 类型；客户端广播该状态
	// 时发的就是这一帧。
	// MethodPublishState is the Member's latest mic/camera self-report. The
	// DataChannel state frame never reaches this process, and a new
	// DataChannel kind is not added. The client sends this when it broadcasts
	// that state.
	MethodPublishState = "publish_state"
	MethodRecordStart  = "record_start"
	MethodRecordStop   = "record_stop"
	MethodHostMute     = "host_mute"
	// MethodHostUnmute 是 Host 侧的恢复：Host 点名重新打开哪些轨道，目标端的
	// 客户端自行恢复，房间里其他人看到的仍是目标自己的状态自报。它的存在让
	// Host 发起的禁麦可以从发起它的同一排控件上撤销。
	// MethodHostUnmute is the Host-side restore: the Host turns named tracks
	// back on, the target's client re-enables them, and the target's own state
	// report is what the rest of the Room sees. It exists so a Host-initiated
	// mute is reversible from the same rail that started it.
	MethodHostUnmute = "host_unmute"
	// MethodShareStart 是共享者发起的共享连接 offer。MethodShareAnswer 把
	// 共享连接的应答交回共享者，形状与 answer 相同；MethodShareStop 是共享
	// 者自己结束这次共享。
	// MethodShareStart carries the sharer's share-connection offer.
	// MethodShareAnswer hands the share-connection answer back to the sharer in
	// the same shape as answer; MethodShareStop ends the share from its owner.
	MethodShareStart  = "share_start"
	MethodShareAnswer = "share_answer"
	MethodShareStop   = "share_stop"
	// MethodHostShareStop 是 Host 停掉别人共享的请求，也是目标连接收到的同一方法
	// 中继帧。校验之后信令只把一帧转给目标连接，不保存、不广播；目标端收到后
	// 自己结束共享并发 share_stop，服务端到那时才清槽并广播快照。
	// MethodHostShareStop is the Host's request to stop another Member's share,
	// and also the relay frame the target connection receives under the same
	// method. After validation signaling writes one frame to the target
	// connection only, stores nothing, and broadcasts nothing; the target ends
	// its share and sends share_stop, which is when the slot is cleared and the
	// snapshot broadcast.
	MethodHostShareStop = "host_share_stop"
	MethodPing          = "ping"
	MethodJoinAccept    = "join_accept"
	MethodJoinReject    = "join_reject"
	MethodAnswer        = "answer"
	MethodSeatUpdate    = "seat_update"
	MethodError         = "error"
	MethodPong          = "pong"
)

// join_reject 与 error 帧携带的错误码。字符串本身就是线上契约：一旦对外发出
// 就不能再改，客户端按字面匹配。
// Error codes carried in join_reject and error messages. The strings are wire
// contract: once sent they never change; clients match them literally.
const (
	// ErrCodeRoomFull 拒绝超出 max_peers 的入会。
	// ErrCodeRoomFull rejects a join beyond max_peers.
	ErrCodeRoomFull = "ROOM_FULL"
	// ErrCodeDuplicateUser 由房间的 Join 返回：user_id 已是成员且口令匹配时，
	// Join 不动座位、把这个码交给调用方；信令层看到它就把本次 join 转成接管，
	// 新连接顶掉旧连接、坐回同一个座位。客户端永远不会收到这个码——它是转入
	// 接管的内部信号，不是对外拒绝。
	// ErrCodeDuplicateUser is what the Room's Join answers when the user_id is
	// already a Member and the password matches: Join leaves the Seat alone and
	// hands this code back, and the signaling layer turns the join into a
	// takeover — the new connection displaces the old one and reclaims the same
	// Seat. No client ever receives it: it is the internal cue to switch to
	// takeover, not an on-the-wire refusal.
	ErrCodeDuplicateUser = "DUPLICATE_USER"
	// ErrCodeInvalidArgument 拒绝字段不合法的入会（room_id/user_id 缺失或为空）。
	// 原有的错误码表里没有「参数不合法」这一档，这里是补上的那一档。
	// ErrCodeInvalidArgument rejects a malformed join (bad room_id/user_id).
	// The existing code table has no invalid-argument tier, so this is that
	// tier.
	ErrCodeInvalidArgument = "INVALID_ARGUMENT"
	// ErrCodeBadLayout 拒绝 m-line 数量或 mid 集合与 Member Layout 不符的
	// offer。走到这里时媒体面一次都不会被调用。
	// ErrCodeBadLayout rejects an offer whose m-line count or mid set differs
	// from the Member's Layout. The media plane is never called.
	ErrCodeBadLayout = "BAD_LAYOUT"
	// ErrCodeBadDirection 拒绝某条 m-line 方向与 Member Layout 不符的 offer。
	// 走到这里时媒体面一次都不会被调用。
	// ErrCodeBadDirection rejects an offer whose per-m-line direction differs
	// from the Member's Layout. The media plane is never called.
	ErrCodeBadDirection = "BAD_DIRECTION"
	// ErrCodeZLMError 报告入会事务里媒体面的失败（协商、绑定或结构错误的
	// answer）。reason 是脱敏后的媒体面说明：查询参数 secret 和 hook_secret
	// 的值已换成 redacted。页面按错误码显示固定中文，不展示这句。
	// ErrCodeZLMError reports a media-plane failure in the join transaction
	// (negotiation, binding, or a structurally wrong answer). The reason is the
	// media plane's message after redaction: secret and hook_secret query values
	// are replaced with redacted. The page shows a fixed sentence for the code
	// and does not display this text.
	ErrCodeZLMError = "ZLM_ERROR"
	// ErrCodeAuthFailed 拒绝 token 与 Room 口令不符的入会。token 缺失与写错
	// 共用这一个码和同一句 reason：区分两者等于告诉未通过验证的客户端到底
	// 哪一步没过。反过来，用空或非法 token 建房是 ErrCodeInvalidArgument——
	// 那时口令还不存在，谈不上不匹配。
	// ErrCodeAuthFailed rejects a join whose token does not match the Room's
	// password. A missing token and a wrong one share this code and one
	// reason: distinguishing them would tell an unauthenticated client which
	// check failed. Creating a Room with an empty or illegal token is
	// ErrCodeInvalidArgument instead: there is no password to mismatch yet.
	ErrCodeAuthFailed = "AUTH_FAILED"
	// ErrCodeNotHost 拒绝非 Host 的 Member 发起的 Host 专属动作（转让、host_mute、
	// host_unmute、host_share_stop、录制）。
	// ErrCodeNotHost rejects a Host-only action (transfer, host_mute,
	// host_unmute, host_share_stop, or record) from a Member who is not the
	// Host.
	ErrCodeNotHost = "NOT_HOST"
	// ErrCodeRecordingBusy 拒绝房间已有录制未停时的第二次开始录制。
	// ErrCodeRecordingBusy rejects a second start while the Room already has
	// one recording.
	ErrCodeRecordingBusy = "RECORDING_BUSY"
	// ErrCodeRecordingGate 拒绝目标 Seat 未解析、最新状态自报里麦克风/摄像头
	// 不是全部打开的开始录制，或当前 Share 不存在、Share Source 还没就绪的录
	// 共享请求。录共享不看共享者的麦克风与摄像头。
	// ErrCodeRecordingGate rejects a start whose target Seat is unresolved or
	// whose latest self-report does not have both mic and camera unmuted, or a
	// share recording request with no active Share or an unresolved Share
	// Source. Recording a share does not check the sharer's mic or camera.
	ErrCodeRecordingGate = "RECORDING_GATE"
	// ErrCodeRecordingDisabled 拒绝被媒体面以「录制功能未开启」驳回的开始录制。
	// 不悄悄当作成功。
	// ErrCodeRecordingDisabled rejects a start the media plane refused because
	// recording is disabled. It is not a silent success.
	ErrCodeRecordingDisabled = "RECORDING_DISABLED"
	// ErrCodeLeaveBlocked 拒绝录制进行中 Host 的显式离开。断线仍然照常离开。
	// ErrCodeLeaveBlocked rejects an explicit leave from the Host while a
	// recording is active. Disconnect still leaves.
	ErrCodeLeaveBlocked = "LEAVE_BLOCKED"
	// ErrCodeTransferBlocked 拒绝录制进行中的转主持。停录和「录制中不能离开」
	// 都挂在现任 Host 上：转出去之后这两件事变成新 Host 的，原 Host 可以离开。
	// 拒绝是为了不在录制中途把停录交给另一个人。停录之后转让恢复。
	//
	// ErrCodeTransferBlocked refuses a Host hand-off while a recording is
	// active. Stopping the recording and the leave block both sit on the
	// current Host: after a hand-off both belong to the new Host, and the
	// former Host may leave. The refusal keeps that decision from moving to
	// someone else mid-recording. Stopping the recording lifts the refusal.
	ErrCodeTransferBlocked = "TRANSFER_BLOCKED"
	// ErrCodeServerRestarted 由服务端主动发出，不回应任何客户端请求：媒体面
	// 重启清掉了所有房间，这条连接入会的房间连同传输一起没了。这帧 error
	// 之后服务端随即关闭连接，客户端应回入会屏重新入会，而不是留在这条再
	// offer 再 join 都被拒的死连接里。
	//
	// ErrCodeServerRestarted is sent by the server on its own, never in
	// answer to a client request: a media-plane restart wiped every Room, so
	// the Room this connection joined is gone with its transports. The
	// service closes the connection right after this error frame; the client
	// is expected back on the join screen, not stranded on a connection
	// whose offers and joins are all refused.
	ErrCodeServerRestarted = "SERVER_RESTARTED"
	// ErrCodeShareBusy 拒绝房间已经有人共享时（包括当前共享者自己重复开始
	// 的）第二次 share_start。房间状态不变，会议继续。
	// ErrCodeShareBusy rejects a second share_start while the Room already
	// has a share, including a repeat by the current sharer. The Room is
	// unchanged and the conference goes on.
	ErrCodeShareBusy = "SHARE_BUSY"
	// ErrCodeNotSharing 拒绝停止一个并没有在共享的人：share_stop 的调用者不是
	// 当前共享者，或 host_share_stop 的目标不是当前共享者，包括房间里没人共享。
	// ErrCodeNotSharing rejects a share stop for someone who is not currently
	// sharing: the caller of share_stop is not the current sharer, or the
	// target of host_share_stop is not the current sharer, including when the
	// Room has no share at all.
	ErrCodeNotSharing = "NOT_SHARING"
)

// ClientMessage 是入站信封：各方法专用的字段都摊在这一个结构上（join 带
// room_id、user_id 和 token，offer 带 SDP）。
// ClientMessage is the inbound envelope: method-specific fields are read from
// the flat message (join carries room_id, user_id and token, offer carries the
// SDP).
type ClientMessage struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
	RoomID        string `json:"room_id,omitempty"`
	UserID        string `json:"user_id,omitempty"`
	// Token 是 join 携带的 Room 口令。第一次入会成功时它被写到 Room 上。缺省
	// 视为空口令：空口令既建不了房，也进不了已存在的房。
	// Token is the Room password on join. The first successful join writes it
	// onto the Room. Absent means empty, which cannot create a Room and cannot
	// enter an existing one.
	Token string `json:"token,omitempty"`
	SDP   string `json:"sdp,omitempty"`
	// AudioMuted 与 VideoMuted 属于 publish_state。用指针是为了把「字段缺失」
	// 和「未静音」区分开。record_start 不发送它们。这里没有 secret 字段：
	// 媒体面 API 的密钥只留在服务端。
	// AudioMuted and VideoMuted are publish_state. Pointers so a missing
	// field is not treated as unmuted. record_start does not send them.
	// There is no secret field: the media-plane API secret stays on the server.
	AudioMuted *bool `json:"audio_muted,omitempty"`
	VideoMuted *bool `json:"video_muted,omitempty"`
	// MuteAudio 与 MuteVideo 在 host_mute 和 host_unmute 上挑选轨道，其他方法
	// 忽略它们。两个都没写的帧会被拒绝而不是当作「全部恢复」：被禁麦的目标是
	// 从自己的 dock 上解除的，Host 恢复时也要点名恢复哪些。
	// MuteAudio and MuteVideo select tracks on host_mute and host_unmute.
	// Other methods ignore them. A frame that names neither is rejected rather
	// than treated as a clear: the target lifts Host-muted from their own dock,
	// and a Host restore names what it restores.
	MuteAudio bool `json:"audio,omitempty"`
	MuteVideo bool `json:"video,omitempty"`
	// Share 只属于 record_start。为真时把房间唯一的录制槽指向当前 Share
	// Source，忽略 user_id；目标不存在或 Share Source 未就绪回 RECORDING_GATE。
	// Slot 已被占用时无论录哪种目标都回 RECORDING_BUSY。
	// Share belongs only to record_start. True points the Room's one recording
	// slot at the active Share Source and ignores user_id; a missing Share or
	// unresolved Share Source answers RECORDING_GATE. A busy slot answers
	// RECORDING_BUSY regardless of which kind of target is requested.
	Share bool `json:"share,omitempty"`
}

// Header 为所有出站消息共用，回带 transaction_id。
// Header is shared by every outbound message and carries the transaction_id
// echo.
type Header struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
}

// ICEServer 是 join_accept 里 ice_servers 数组的一项（标准 RTCIceServer
// 形状）。媒体面报 ICE 关闭时数组仍在，只是为空。
// ICEServer is one entry of join_accept's ice_servers array (the standard
// RTCIceServer shape). The array is present but empty when the media plane
// reports ICE disabled.
type ICEServer struct {
	URLs []string `json:"urls"`
}

// JoinAccept 放一名 Member 入会：落进的房间、自己的 id、Layout，以及要用的
// ICE 服务器。
// JoinAccept admits a Member: the Room they landed in, their id, their
// Layout, and the ICE servers to use.
type JoinAccept struct {
	Header
	RoomID     string        `json:"room_id"`
	UserID     string        `json:"user_id"`
	Layout     layout.Layout `json:"layout"`
	ICEServers []ICEServer   `json:"ice_servers"`
}

// JoinReject 带线上错误码拒绝一次入会。
// JoinReject refuses a join with its wire error code.
type JoinReject struct {
	Header
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// ErrorMessage 在已建立的会话上报告协议或媒体面的失败。
// ErrorMessage reports a protocol or media-plane failure on an established
// session.
type ErrorMessage struct {
	Header
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Answer 递上协商好的 SDP 与传输 id。它只在全部 Seat 表绑定完成之后才发出，
// 所以回滚掉的入会不会给客户端留下任何 answer。
//
// Token 是媒体面在 negotiate 时返回的每传输随机串（deleteRandStr）。Member
// 拿它去请求 webRoomInfo。浏览器可以忽略这个字段。它不是 join 时的
// Room 口令。
// Answer delivers the negotiated SDP and the transport id. It is sent only
// after every Seat table has been bound, so a rolled-back join leaves the
// client with no answer at all.
//
// Token is the per-transport random string the media plane returned on
// negotiate (deleteRandStr). A member uses it for webRoomInfo. The
// browser may ignore the field. It is not the Room password on join.
type Answer struct {
	Header
	SDP         string `json:"sdp"`
	TransportID string `json:"transport_id"`
	Token       string `json:"token"`
}

// Pong 应答 ping。
// Pong answers a ping.
type Pong struct {
	Header
}

// HostMute 是目标 Member 收到的禁麦转发。Audio 与 Video 即使为 false 也显式
// 写明，只禁视频不会被误读成两个都禁。信令不保存禁麦状态也不做扇出：房间里
// 其他人看到的是目标自己的状态自报。
// HostMute is the relay a target Member receives. Audio and Video are explicit
// even when false, so a video-only mute is not mistaken for both. Signaling
// does not store the mute and does not fan it out: the target's own state
// report is what the rest of the Room sees.
type HostMute struct {
	Header
	UserID string `json:"user_id"`
	Audio  bool   `json:"audio"`
	Video  bool   `json:"video"`
}

// HostUnmute 是目标 Member 收到的恢复转发：被点名的轨道自行重新打开。Audio
// 与 Video 即使为 false 也显式写明，只恢复视频不会被误读成两个都恢复。信令
// 同样不保存、不扇出——与 HostMute 同形同默。
// HostUnmute is the restore relay a target Member receives: the named tracks
// turn back on by themselves. Audio and Video are explicit even when false, so
// a video-only restore is not mistaken for both. Signaling does not store the
// restore and does not fan it out — same shape, same silence, as HostMute.
type HostUnmute struct {
	Header
	UserID string `json:"user_id"`
	Audio  bool   `json:"audio"`
	Video  bool   `json:"video"`
}

// HostShareStop 是目标 Member 收到的停共享中继：带着目标 user_id 供目标确认
// 这一帧确实是给自己的。信令不保存这次请求，也不广播给其他人；目标端收到后
// 自己走停止流程并发 share_stop，服务端到那时才清掉共享槽并广播座位快照。
// HostShareStop is the stop-share relay a target Member receives, carrying
// the target user_id so the target can confirm the frame is its own. Signaling
// stores nothing and broadcasts to no one: the target runs its own stop and
// sends share_stop, and the share slot is cleared and the seat snapshot
// broadcast at that point.
type HostShareStop struct {
	Header
	UserID string `json:"user_id"`
}
