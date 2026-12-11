// Package protocol is the wire contract between a client and the Signaling
// Service: the WebSocket method names, the message envelopes both directions
// use, and the error codes a rejection carries.
//
// Nothing here has behaviour. Keeping it separate is what lets the Signaling
// Service and the tests that speak the protocol talk about the same names
// without either depending on the other.
package protocol

import "github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"

// WebSocket method names. Every inbound and outbound frame names itself in its
// "method" field.
const (
	MethodJoin         = "join"
	MethodOffer        = "offer"
	MethodLeave        = "leave"
	MethodTransferHost = "transfer_host"
	// MethodPublishState is the Member's latest mic/camera self-report. The
	// DataChannel state frame never reaches this process, and a new
	// DataChannel kind is not added. The client sends this when it broadcasts
	// that state.
	MethodPublishState = "publish_state"
	MethodRecordStart  = "record_start"
	MethodRecordStop   = "record_stop"
	MethodHostMute     = "host_mute"
	// MethodHostUnmute is the Host-side restore: the Host turns named tracks
	// back on, the target's client re-enables them, and the target's own state
	// report is what the rest of the Room sees. It exists so a Host-initiated
	// mute is reversible from the same rail that started it.
	MethodHostUnmute = "host_unmute"
	MethodPing       = "ping"
	MethodJoinAccept = "join_accept"
	MethodJoinReject = "join_reject"
	MethodAnswer     = "answer"
	MethodSeatUpdate = "seat_update"
	MethodError      = "error"
	MethodPong       = "pong"
)

// Error codes carried in join_reject and error messages. The strings are wire
// contract: they are stable once chosen (design doc section 6.3).
const (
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
	// ErrCodeAuthFailed rejects a join whose token does not match the Room's
	// password. A missing token and a wrong one share this code and one
	// reason: distinguishing them would tell an unauthenticated client which
	// check failed. Creating a Room with an empty or illegal token is
	// ErrCodeInvalidArgument instead: there is no password to mismatch yet.
	ErrCodeAuthFailed = "AUTH_FAILED"
	// ErrCodeNotHost rejects a Host-only action (transfer, host_mute,
	// host_unmute, or record) from a Member who is not the Host.
	ErrCodeNotHost = "NOT_HOST"
	// ErrCodeRecordingBusy rejects a second start while the Room already has
	// one recording.
	ErrCodeRecordingBusy = "RECORDING_BUSY"
	// ErrCodeRecordingGate rejects a start whose target Seat is unresolved or
	// whose latest self-report does not have both mic and camera unmuted.
	ErrCodeRecordingGate = "RECORDING_GATE"
	// ErrCodeRecordingDisabled rejects a start the media plane refused because
	// recording is disabled. It is not a silent success.
	ErrCodeRecordingDisabled = "RECORDING_DISABLED"
	// ErrCodeLeaveBlocked rejects an explicit leave from the Host while a
	// recording is active. Disconnect still leaves.
	ErrCodeLeaveBlocked = "LEAVE_BLOCKED"
	// ErrCodeTransferBlocked 拒绝录制进行中的转主持。一场录制只有 Host 能停：
	// 转出去之后原 Host 只是普通 Member，可以径直离开，这场录制就没人管了。
	// 停录之后转让恢复。
	//
	// ErrCodeTransferBlocked refuses a Host hand-off while a recording is
	// active. Only the Host can stop one: a former Host is an ordinary Member
	// free to leave, which would strand the recording with nobody in control.
	// Stopping the recording lifts the refusal.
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
)

// ClientMessage is the inbound envelope: method-specific fields are read from
// the flat message (join carries room_id, user_id and token, offer carries the
// SDP).
type ClientMessage struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
	RoomID        string `json:"room_id,omitempty"`
	UserID        string `json:"user_id,omitempty"`
	// Token is the Room password on join. The first successful join writes it
	// onto the Room. Absent means empty, which cannot create a Room and cannot
	// enter an existing one.
	Token string `json:"token,omitempty"`
	SDP   string `json:"sdp,omitempty"`
	// AudioMuted and VideoMuted are publish_state. Pointers so a missing
	// field is not treated as unmuted. record_start does not send them.
	// There is no secret field: the media-plane API secret stays on the server.
	AudioMuted *bool `json:"audio_muted,omitempty"`
	VideoMuted *bool `json:"video_muted,omitempty"`
	// MuteAudio and MuteVideo select tracks on host_mute and host_unmute.
	// Other methods ignore them. A frame that names neither is rejected rather
	// than treated as a clear: the target lifts Host-muted from their own dock,
	// and a Host restore names what it restores.
	MuteAudio bool `json:"audio,omitempty"`
	MuteVideo bool `json:"video,omitempty"`
}

// Header is shared by every outbound message and carries the transaction_id
// echo.
type Header struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
}

// ICEServer is one entry of join_accept's ice_servers array (the standard
// RTCIceServer shape). The array is present but empty when the media plane
// reports ICE disabled.
type ICEServer struct {
	URLs []string `json:"urls"`
}

// JoinAccept admits a Member: the Room they landed in, their id, their
// Layout, and the ICE servers to use.
type JoinAccept struct {
	Header
	RoomID     string        `json:"room_id"`
	UserID     string        `json:"user_id"`
	Layout     layout.Layout `json:"layout"`
	ICEServers []ICEServer   `json:"ice_servers"`
}

// JoinReject refuses a join with its wire error code.
type JoinReject struct {
	Header
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// ErrorMessage reports a protocol or media-plane failure on an established
// session.
type ErrorMessage struct {
	Header
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Answer delivers the negotiated SDP and the transport id. It is sent only
// after every Seat table has been bound, so a rolled-back join leaves the
// client with no answer at all.
//
// Token is the per-transport random string the media plane returned on
// negotiate (deleteRandStr). A member uses it for webrtc_sfu_info. The
// browser may ignore the field. It is not the Room password on join.
type Answer struct {
	Header
	SDP         string `json:"sdp"`
	TransportID string `json:"transport_id"`
	Token       string `json:"token"`
}

// Pong answers a ping.
type Pong struct {
	Header
}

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
