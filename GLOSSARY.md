# GLOSSARY

Domain vocabulary for ZLMediaKit. Terms here are the ones this repo actually uses in code and in discussion; when a skill needs to name one of these concepts, use these words.

Keep this file small. Add a term only when it has been the source of a real ambiguity.

## Media plane

**MediaSource**
The abstract base for anything that can be published to and played from: `class MediaSource : public TrackSource, public std::enable_shared_from_this<MediaSource>` (`src/Common/MediaSource.h`). Identified by a schema plus a `MediaTuple`. Concrete subclasses like `RtspMediaSource` own a `RingBuffer` that fans packets out to every attached reader. This is the unit that "a stream" refers to.

**MediaTuple**
The `vhost / app / stream` triple (plus optional `params`) that addresses a `MediaSource`; `shortUrl()` returns `vhost/app/stream`. Not the full URL — schema lives on the `MediaSource` itself.

**Sibling source**
One of the several `MediaSource`s a `MultiMediaSourceMuxer` keeps under one `MediaTuple`, one per schema (rtsp/rtmp/ts/fmp4/hls…). Siblings register and deregister independently of each other — `startRecord`/`stopRecord` toggles exactly one, so a sibling can die while the RTSP source stays registered — and each of those events is a same-tuple `kBroadcastMediaChanged`. A tuple alone therefore cannot tell a sibling's deregistration from the death of the source a Seat reads; reconciliation must compare schema as well.
_Avoid_: 兄弟流, 同名源当同一颗

**Track**
A single audio or video stream inside a `MediaSource`, obtained via `TrackSource::getTracks()` / `getTrack(TrackType)`. Distinguished by `TrackType` (`TrackVideo`, `TrackAudio`). One `MediaSource` normally has one video and/or one audio `Track`.

**TrackSource**
The interface (`src/Extension/Track.h`) exposing `getTracks()` / `getTrack(type)`. `MediaSource` implements it; so does anything that can be read from track-by-track rather than packet-by-packet.

## WebRTC plane

**RtcMedia**
One `m=` section of an SDP: `type`, `mid`, `direction`, codec plans, SSRCs, ICE/DTLS/extmap attributes (`webrtc/Sdp.h`). This is the parsed SDP model, not a live stream.

**mid**
The `a=mid:` label identifying one `RtcMedia` within a session. Under BUNDLE, all `mid`s share a single transport. A browser assigns `mid`s sequentially in transceiver creation order (`"0"`, `"1"`, …) and cannot produce a sparse set without munging SDP, so a `mid` is a positional index, not an identity. Do not use it to name a Seat; use `seat_id`. What a `mid` *does* do is survive source switching: a conference Seat keeps its `mid`s while the occupant changes.

**MediaTrack**
The runtime binding between an SDP `RtcMedia` and the packet path (`webrtc/WebRtcTransport.h`). Holds the pointer to `RtcMedia`, answer/offer SSRCs, the send-side `NackList`, and `RtpSwitchCorrector`. One `MediaTrack` per non-application `m=` section.

**rtp_id**
The string on a `MediaTrack` identifying which upstream stream is currently bound to this output track — normally an SSRC. Empty means unbound. Rebinding is how a conference seat is handed from one publisher to another.

**RtpSwitchCorrector**
Maintains a fixed seq/timestamp offset per send-side `MediaTrack` so that swapping the upstream source does not make the receiver's jitter buffer see a jump. Offsets are recomputed only when signalled (`onSourceSwitch`), not inferred from packet discontinuities.

**Mixed batch**（混排批）
A ring batch (one `PacketCache` flush) that carries packets of both track types. `FlushPolicy` compares each arriving packet's timestamp against *its own type's* last stamp, and the triggering packet joins the *next* batch (`src/Common/MediaSource.cpp`), so batches are normally single-type runs; a mixed batch occurs only when one type's packet interrupts a same-timestamp multi-fragment run of the other, and it always alternates with pure batches.

**WebRtcTransportImp**
The shared implementation base for `WebRtcPusher` (recv), `WebRtcPlayer` (send), `WebRtcTalk`, and `WebRtcRoomPeer`. Owns the SDP pair, the SRTP sessions, and the per-`mid` lookup tables. New transport types are added by subclassing this and registering via `WebRtcPluginManager`.

**WebRtcRoomPeer**
The media-plane peer connection of one **Member**: one **Uplink** plus that connection's **Seat** table. It is not a **Member**, and it is not a **Room**.
_Avoid_: SFU, WebRtcSfuTransport, calling a Member a Peer

**WebRtcPluginManager**
The registry mapping a `type` query parameter (e.g. `play`, `push`) to a transport factory. Registration is additive: a new type can be added without touching existing transport code.

## Conference plane

**Room**
One conference, addressed by `roomId` (which doubles as the `MediaTuple.app` of every member's `MediaSource`). A Room is destroyed when its last Member leaves.
_Avoid_: channel, session

**Room password**
The join secret owned by one **Room** and set by the **Member** who creates that Room. It admits later joins to that Room alone.
_Avoid_: room_password, deployment password, ini 口令

**Seat**
The downlink slot for one remote participant in a Room: a pair of `m=` sections (one video, one audio) sharing one `seat_id`. A Seat is not owned by anyone; it is rebound from one participant to the next without renegotiation. Which `mid`s carry a Seat varies per Member (they are contiguous in transceiver creation order), so a Seat is identified by `seat_id`, never by a `mid` value.
_Avoid_: 单条 m-line 当座位, track slot, 固定 mid 对

**Seat ring reader**
The one ring reader a **Seat** uses to take packets from the occupant's `RtspMediaSource`.
_Avoid_: video reader, audio reader, 双 reader

**Uplink**
A Member's own pair of `m=` sections (audio + video) carrying their published stream to the server. The Uplink is not a Seat.
_Avoid_: 上行座位

**Layout**
The full `m=` inventory a Member receives at join and that never changes afterwards: the Member's Uplink, the Room's downlink Seats, and a tail **Share Slot** pair that belongs to no Seat. Every Seat in the Room appears whether or not it is occupied, so the only Seat a Layout omits is the Member's own. `mid` values are **contiguous** (`0, 1, 2, …`) and carry no Seat meaning — they must be, because a browser assigns `mid`s sequentially in transceiver creation order and can only produce a hole by munging the SDP text, which the specification forbids. A Seat is identified by `seat_id` alone; a Member's own Seat is the one `seat_id` in `1..max_peers` that no `m=` section names. See ADR 0005.
_Avoid_: offer 模板, Layout Slot, 视觉布局（屏幕上的排布叫「视图」；前端 `client.js` 里那个 `renderLayout()` 是旧名遗留）

**Share**
A presentation that at most one **Member** in a **Room** shows to everyone at a time: a screen, window, or tab they pick for the moment. A Room allows only one Share at a time: the unique Share Slot is claimed before the media plane negotiates, and a second start while it is occupied — including the current sharer starting again — is refused without disturbing the meeting or the active Share. It travels over an on-demand second transport beside the meeting transport and does not renegotiate the meeting connection. Any joined, negotiated Member can start one. It ends when the sharer stops, leaves or disconnects, or is replaced by a **Takeover** of their `userId`; the slot then becomes free for another Member. See ADR 0015.
_Avoid_: 投屏, 屏幕共享流

**Share Slot**
The pair of `recvonly` m-line sections at the tail of every Member's **Layout**, reserved for whichever Member is sharing: video first, then audio, with `seat_id` empty (JSON `null`). It belongs to no **Seat**, is not listed in a seat roster, and stays fixed for the whole meeting.
_Avoid_: 共享座位, 屏幕座位

**Share Source**
The `MediaSource` one active **Share** publishes, named `<userId>.share` (the sharer's `user_id` plus `.share`). Viewing Members read it through the **Share Slot**; the sharer's own viewing connection never subscribes to their own Share Source. A Share Source registering or deregistering flips only the Share-ready flag, never the sharer's **Seat Resolution**.
_Avoid_: 共享流座位, 屏幕源

**Occupant**
The Member currently bound to a Seat.

**Seat Declaration**
What a Seat is asked to read, independent of whether that flow exists: an `rtp_id` (the Occupant's `userId`), a `stream`, and the pair of `mid`s. Stored for as long as the Seat is occupied, including across the target member going offline.

**Seat Resolution**
A Seat Declaration having been resolved to an actual `RtspMediaSource` in the global MediaSource table, keyed by `(vhost, app, stream)`. Resolution is a cache, not an identity: it is dropped when the source deregisters and redone when a source with the same tuple registers again, possibly as a different object.
_Avoid_: bound, 绑定成功 (both conflate declaration with resolution)

A Seat Declaration and its Resolution are orthogonal: `bound` reports the former, `resolved` the latter.

**Member**
A conference participant: a `userId` in a Room, with a meeting transport and, while sharing, one additional short-lived share transport; holds at most one occupied Seat.
_Avoid_: 参会者对象, peer

**Host**
The single **Member** an occupied **Room** holds responsible for recording one **Member**'s **Uplink** or the current **Share Source**, for **Host-muted**, and for stopping another Member's **Share** (the stop request is relayed to the target connection only; the target ends the Share itself). The first Member becomes Host; leave passes it to the next Member still present, in join order; the Host may transfer it to another Member in the Room; **Takeover** keeps it with the same Member; an empty Room has no Host.
_Avoid_: 主持人, moderator, owner

**Recording**
The **Host**'s capture of either one **Member**'s **Uplink** or the current **Share Source**. Only the **Host** is told it is happening. A **Room** has one Recording at a time; a second start is refused and does not switch targets. It ends when the **Host** stops it, when the recorded target ends (the Member leaves, or the **Share** ends), or when the **Host** leaves; it does not pass to the next **Host**. When a **Share** ends while the Recording points at it, the file goes to the **Host** still present.
_Avoid_: 录制标识, 混流

**Host-muted**
A collaborative silence of a **Member**'s microphone, camera, or both, asked for by the **Host**, which that Member may lift. The **Uplink** carries a silent audio track and/or black video frames; remote **Tile**s show the avatar placeholder rather than those black frames.
_Avoid_: 关掉, 禁用, force-mute, 强制禁麦

**Chat message**
A line of text one **Member** addresses to the other **Members** of the same **Room**.
_Avoid_: 消息

**Takeover**
A Member reconnecting with a `userId` that is still recorded in the Room: their previous meeting transport and, when they were sharing, share transport are deleted, the share slot and Share are cleared, and they are re-joined into the same Seat rather than refused. The new page starts from an empty share row and does not resume the previous capture. Takeover is what makes a dropped connection recoverable without leaking a Seat.
_Avoid_: 重连, DUPLICATE_USER

**Signaling Service**
The Go process that owns Room, Seat, and Layout state, and drives the media plane through HTTP. The media plane holds no Room semantics: it only knows which `MediaSource` a `mid` should read from.
_Avoid_: 信令层, 服务端 (both too broad — the media plane is also a server)

**Hook secret**
A shared secret that, once set, lets a caller outside loopback invoke the **Signaling Service**'s media-plane hooks.
_Avoid_: token, api secret, 房间口令

## Repository

**基线**:
The official ZLMediaKit commit history this fork tracks.
_Avoid_: 上游

## Meeting client

**关掉**:
The user has turned their own microphone, camera, or the sound of the **Share** they are viewing (their own end only) off. The control stays usable so they can turn it back on.
_Avoid_: 禁用, muted-as-error

**禁用**:
A meeting control that has no device behind it, so it cannot be used.
_Avoid_: 关掉

**禁止**:
The **Host** turns a **Member**'s microphone or camera off (`host_mute`), including the Host acting on themselves from the local Tile rail. Either side can lift it: the target re-opens from their own dock, or the Host cancels with a restore (`host_unmute`) which re-opens the tracks for them. Distinct from **关掉**, which is the dock path and does not install silent/black uplink tracks.
_Avoid_: 禁用, 关掉

**Big window**:
The on-screen area of the speaker view that holds one **Tile**, the **Pinned** Member's or the **Share**, above the row of small Tiles. In a two-person room there is no row: the other Tile floats over it.
_Avoid_: 主舞台, 舞台, stage, 大窗格

**Tile**:
The on-screen cell that stands for one **Seat** (or for the local preview). It is a view, not a stream: the same Seat can be moved between the grid, the **Big window** and the row of small ones without anything being rebuilt.
_Avoid_: 磁贴

**Sidebar**:
The column on the right of the meeting screen, holding the participants list and the chat. It starts collapsed on every admission and opens from the tab at the top-right of the tile area whose top edge aligns with the tiles; collapsing it returns the selected pane to participants and leaves unread chat marked on that tab. While docked its width can be dragged wider and the dragged width is remembered; below 900px it is a drawer over the tile area whose width belongs to the breakpoint. Its collapsed/expanded state is not remembered across reloads.
_Avoid_: 右栏, 右侧栏

**Pinned**:
The **Member** whose Tile is shown in the **Big window**. Purely local UI state: it is never signalled and does not survive leaving the room. It is what decides between the grid and the speaker view — one state, not a mode of its own. When the big window shows a **Share**, there may be no **Pinned** **Member**.
_Avoid_: pin, 置顶, 焦点

**网页全屏（Page Fullscreen）**:
The page-level fullscreen state of the **Share**: the picture fills the browser viewport with the top bar, the **Sidebar**, the **Tile** strip and the dock hidden, without calling the browser's Fullscreen API. Esc, the overlay exit button, share end or a sharer change leaves it; a refused **真全屏** request lands here instead.
_Avoid_: 页内放大, 网页内放大

**真全屏（True Fullscreen）**:
The browser's Fullscreen API applied to the **Share** **Tile** itself. The browser's native Esc leaves it; a refused request falls back to **网页全屏**.
_Avoid_: 浏览器全屏, 原生全屏

**共享画质档（Share Quality Tier）**:
The sending-side encoding tier a sharer picks in the hover overlay: **高清** (cap 1280×720, up to 1.2Mbps), **超清** (cap 1920×1080, up to 2.5Mbps, the default for every share), and **原画** (no resolution cap, up to 6Mbps). Menu labels are descriptive words with no resolution numbers; **原画** clears any absolute resolution cap left by the previous tier. Switching a tier only writes the share sender's encoding parameters — never reopens capture or renegotiates the meeting connection — and rolls back with a notice on failure.
_Avoid_: 共享分辨率, 清晰度档位

**已加入时长**:
The wall-clock time since this **Member**'s own `join_accept`, when the meeting screen appears, shown in the top bar as `hh:mm` floored to whole minutes with unbounded hours. Purely local display: it starts over on every rejoin and is not a property of the **Room**.
_Avoid_: 会议时长, 房间时长

## Naming notes

Avoid these:
- "stream" when you mean `MediaSource` — say `MediaSource`.
- "track" when you mean `RtcMedia` — an `RtcMedia` is the SDP section; a `MediaTrack` is the runtime binding; a `Track` is a codec-level stream inside a `MediaSource`. All three are distinct.
- "channel" for anything other than `RtpChannel`, which is the receive-side simulcast/RID path.
- "上游" when you mean **基线**. In the media plane, upstream is the source currently bound through `rtp_id`.
