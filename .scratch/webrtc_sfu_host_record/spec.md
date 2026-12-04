# webrtc_sfu_host_record: Room 口令、Host、协作禁麦镜与单路上行录制

**Status:** ready-for-agent

依据：会话中 `/grill-with-docs` 闭合决策；UI 第四轮原型结论见
[`.scratch/webrtc_sfu_frontend/prototype-notes.md`](../webrtc_sfu_frontend/prototype-notes.md)；
Cursor 计划 `sfu_feature_grill`。术语依据 [`GLOSSARY.md`](../../GLOSSARY.md)（本规格新增 **Host**、
**Host-muted**、Room 口令语义，落地时写入 glossary）。ADR：0001–0004、0006（口令从部署配置改为
Room 归属后需修订或新 ADR）。不改媒体面 C++。

## Problem Statement

现有 Signaling Service 与会议前端已经能开一场平等成员的会议：入会、Seat、Layout、聊天、
静音关摄像头、参会者列表与连接质量。但还缺几件会议里常见、且可以只用前端 + Signaling、
调用媒体面**已有**能力完成的事：

1. 口令是部署级全局一份，不能「创建 Room 的人设本房口令、后来者对上才进」。
2. 没有 **Host**：无法指定谁能录制、谁能禁止他人麦镜、谁离开后主持权如何传下去。
3. 不能把某一 Member 的上行录成可预览、可选下载的片子（媒体面已有按流 `startRecord`）。
4. 入会与会中 UX 缺口：口令可见性、会中复制邀请链接、参会者行同时看到麦与摄、被 Host
   禁止后的临时提示。

使用者需要的是：用口令建/进房、有唯一 Host、Host 能禁麦镜并录某一成员的上行、录完在侧栏
底托预览下载，且界面按已选定的原型结构呈现。

## Solution

在 Signaling Service 上把 **Room 口令**、**Host**、**录制互斥与媒体 REST 代理**、**host_mute
转发**做成房间状态与 WebSocket 协议的一部分；前端按原型接线：Tile 悬停主机操作轨、录制胶囊、
Sidebar 底托预览、参会者单行（麦·摄·信号格）、入会口令眼睛、会中顶栏链接弹出、标题下临时
Host-muted 提示（主题色、可关、自动消失）。录制走媒体面已有 `startRecord` / `stopRecord` /
`getMp4RecordFile` / `downloadFile`，浏览器不碰 `secret`。Host-muted 为协作式：目标端推黑画布
与静音轨，可自行再开。

## User Stories

### Room 口令与入会

1. As a Member creating a Room, I want my join `token` (4–32 letters or digits) to become that Room’s password, so that later joiners must know the same token.
2. As a Member joining an existing Room, I want a wrong or missing token to fail with `AUTH_FAILED`, so that I know to fix the password rather than the room name.
3. As a Member, I want an empty password to be rejected when creating a Room, so that open rooms are not created by accident.
4. As a Member, I want password characters limited to `[A-Za-z0-9]` (no `-`/`_`), so that the hint matches what the server accepts.
5. As a Member, I want the join form password field to show placeholder text「字母或数字」, so that I am not steered toward special characters.
6. As a Member, I want a show/hide eye on the password field (hidden by default), so that I can verify what I typed without leaving the form.
7. As a Member, I want the「加入会议」button to keep its existing look and placement, so that the join flow does not feel redesigned for no reason.
8. As a Member, I want the join screen not to show a room link, so that sharing happens only after I am in the meeting.
9. As a Member pasting a shared URL with `room` and `token` query params, I want room and password prefilled and username empty, so that I only type my name.
10. As an operator, I want the deployment-wide `room_password` in `sigConf.ini` to stop gating joins, so that passwords are per Room, not per process.
11. As two Members racing to create the same new `room_id`, I want Room creation serialized so the second join is treated as joining the first Room and must match its password, so that two different passwords cannot both “win”.

### Host

12. As the first Member in a Room, I want to become Host automatically, so that every Room has exactly one Host without a separate election UI.
13. As a Member, I want to see who the Host is (badge on Tile and Sidebar), so that I know who can record and mute others.
14. As Host leaving the Room, I want Host to pass to the next Member still present in join order, so that the Room never stays hostless while occupied.
15. As Host reconnecting via Takeover, I want to keep Host, so that a blip does not demote me.
16. As Host, I want to transfer Host to another Member who is currently in the Room, so that I can hand off without leaving.
17. As a non-Host, I want transfer and record controls unavailable, so that I cannot act as Host by accident.
18. As Members in an empty Room after the last leave, I want Host cleared, so that the next creator is Host again.
19. As a Member, I want `host_user_id` in the room snapshot (`seat_update` or equivalent), so that my UI stays consistent after someone else transfers Host.

### Host-muted（协作禁麦镜）

20. As Host, I want to disable another Member’s microphone only, camera only, or both, from the Tile hover rail, so that I can quiet disruption without kicking them.
21. As a Member targeted by Host-mute, I want my uplink replaced with a black canvas and/or silent audio track as appropriate, so that others see intentional black/silence rather than a frozen last frame.
22. As a Member targeted by Host-mute, I want a temporary tip under the meeting title saying I was muted (theme-coloured), so that I notice without a permanent banner.
23. As a Member seeing that tip, I want it to disappear after a few seconds, so that it does not permanently steal vertical space.
24. As a Member seeing that tip, I want to dismiss it with a close control, so that I can clear it immediately.
25. As a Member who was Host-muted, I want to turn my mic and/or camera back on myself from the dock, so that Host-mute is not a permanent lock.
26. As Host, I want mute commands to go over WebSocket (not a new DataChannel kind), so that we stay within media-plane relay limits (`chat` / `state` only).
27. As Signaling Service, I want non-Host mute attempts rejected, so that Members cannot mute each other.

### 录制（单路上行）

28. As Host, I want to start recording any Member’s uplink (including myself) from the Tile hover rail, so that I capture that person’s audio and video as published to the media plane.
29. As Host, I want recording refused unless the target’s mic and camera are both enabled (`state` not muted) and their Seat is `resolved`, so that I do not start an empty or listen-only recording.
30. As Host, I want at most one in-flight recording in the Room, so that other members’ record controls are disabled while one runs.
31. As Host, I want a recording-in-progress capsule on the canvas, so that I see who is being recorded.
32. As Host, I want leave blocked with a theme-coloured tip while recording is active, so that I stop recording before exiting.
33. As Host, I want recording to stop automatically if the target Member leaves, so that the task does not hang on a dead MediaSource.
34. As Host stopping a recording, I want a Sidebar bottom tray with preview and optional download, so that the meeting tiles stay unobstructed.
35. As Host, I want the preview copy to state that the file is that Member’s uplink, not a mixed room view, so that expectations match media-plane behaviour.
36. As Host, I want a theme-coloured error if the media plane has recording disabled, so that I am not left with a silent no-op.
37. As a non-Host, I want no usable start-record control, so that only Host can record.
38. As Signaling Service, I want to call media-plane record/list/download APIs with the server secret and expose only safe URLs to the browser, so that `secret` never reaches the client.
39. As Host downloading, I want the file delivered through the Signaling Service proxy (or equivalent gated path), so that downloadRoot and secret stay server-side.

### 会中 UX（链接、列表、提示主题）

40. As a Member in a meeting, I want the top-bar「链接」button to copy the invite URL to the clipboard on the first click, so that I can share without a second copy step. No popover or dialog.
41. As a Member, I want copy success feedback in the same visual language as other meeting tips, so that the UI feels consistent.
42. As a Member, I want each Sidebar participant on one row: host badge, name, mic icon, camera icon, and signal-bar quality (`SfuQuality.iconFor`), so that mute and link quality are scannable without wrapping.
43. As a Member, I want camera on/off reflected from DataChannel `state.video_muted`, so that the list matches what others already broadcast.
44. As a Member, I want all tips (Host-muted, leave blocked, record unavailable, copy) to use meeting theme CSS variables / `.meeting-toast` language, so that nothing looks from another product.

### 运维与收尾

45. As a developer, I want glossary terms Host, Host-muted, and Room password recorded, so that later tickets use one vocabulary.
46. As a maintainer, I want ADR text updated so Room password is no longer described as an ini-only deployment secret, so that docs match behaviour.
47. As a maintainer, after all tickets for this spec land, I want this round’s throwaway prototype HTML files deleted, with the fourth-round conclusions kept in `prototype-notes.md`, so that agents are not confused by obsolete mock UIs.

## Implementation Decisions

**Constraint.** Only the Signaling Service and the meeting front end change. Media-plane C++ is unchanged. Capabilities used: existing SFU negotiate/bind/delete/hooks, DataChannel `chat`/`state`, and generic record/download/config HTTP APIs.

**Room password.** Owned by the Room, set by the first successful join’s `token`, compared with constant-time equality on later joins. Charset `[A-Za-z0-9]`, length 4–32, empty forbidden. Deployment `room_password` is removed or ignored. Concurrent creates of the same `room_id` serialize; the loser authenticates against the winner’s password.

**Host.** Exactly one Host per occupied Room. First Member is Host. Leave of Host assigns the next still-present Member in join order. Takeover preserves Host for that `user_id`. Transfer only Host → in-room Member. Snapshot carries `host_user_id`. Empty Room clears Host.

**Host-muted.** Collaborative only. Signaling relays `host_mute` / clear over WebSocket. Target client `replaceTrack`s black canvas and/or silent audio, broadcasts `state`, shows ephemeral tip under meeting title (auto-dismiss + dismiss control, theme colours). Target may self-restore via dock. Not enforceable against a modified client.

**Recording.** Host-only; one recording per Room; target any Member including self; media `startRecord`/`stopRecord` on `(vhost, app=room_id, stream=user_id)` MP4. Gates: Host, no active recording, target present, `resolved`, recent `state` both unmuted. Target leave stops recording. Host leave while recording is refused with tip. After stop: list/download via Signaling proxy; UI = Sidebar bottom tray. Not a mixed conference file.

**Protocol.** New WS methods (names may vary but semantics fixed): transfer host, host mute, record start/stop; room snapshot fields for host and recording mutex; errors for auth, gate failures, media record disabled.

**Front-end structure (from prototypes).** Host actions on Tile hover rail + recording capsule; Sidebar bottom tray for preview; participant row A with mic, cam, signal bars; join eye + password placeholder「字母或数字」; invite link only in-meeting as the top-bar「链接」button, which copies the URL on click (toast on success, no popover); Host-muted tip under title, ephemeral.

**P2 debt (in scope if capacity allows, else follow-on).** Speech highlight → local Pinned; quality-degradation tip; media liveness gating join/offer.

**Cleanup.** After all implementation tickets for this spec are done, delete the listed throwaway prototype HTML files from this grilling round; keep `prototype-notes.md` fourth-round table.

## Testing Decisions

**What makes a good test.** Assert externally observable behaviour only: WebSocket message sequences, `join_reject` / `error` codes, fake media-plane request logs, and front-end hooks / DOM-visible state. Do not assert internal function call counts or private Room mutex shapes.

**Seams (confirmed).**

1. **Primary — Signaling WebSocket + fake media plane.** Black-box client against the Signaling Service; `fakeplane` records HTTP. Covers Room password, Host lifecycle, `host_mute` authorization, record gates and lifecycle, leave-while-recording refusal, and proxied download/list shapes as far as the fake supports.
2. **Secondary — media client unit tests.** Request encoding for record/stop/list/download/config probe against `fakeplane`, prior art: existing `media_test.go`.
3. **Front-end observable behaviour.** Existing `__sfu*` hooks / browser suite style: password eye and validation, one-click invite copy, participant row fields, ephemeral tip show/dismiss, self-restore after Host-mute. Prior art: frontend issues under `.scratch/webrtc_sfu_frontend/`.

**Not a seam.** Media-plane C++, real camera capture, mixed-room composition.

## Out of Scope

- Media-plane C++ changes (simulcast layer select, dual camera+screenshare uplink, server-enforced mute, new DataChannel kinds, mixed-room recording).
- Chat history, DM, attachments, raise hand, kick, force-mute that survives a malicious client.
- Multi-instance Signaling, Room persistence across process death.
- `max_peers` above 9.
- Client-facing `webrtc_sfu_info` as a product feature.
- Replacing Takeover with `DUPLICATE_USER` reject.
- Keeping this round’s throwaway prototypes after the feature ships (they are deleted on completion).

## Further Notes

**Vocabulary to add to GLOSSARY when landing domain docs:** Host; Host-muted; Room password (Room-scoped, not deployment ini).

**ADR:** Revise ADR-0006 consequences (or add a short ADR) so Room password is no longer “the ini room_password”; ini no longer owns join auth.

**Prototype primary sources (delete after all tickets done):**
`prototype-host-record.html`, `prototype-host-record-c-rows.html`, `prototype-host-record-preview.html`,
`prototype-people-row-bars.html`, `prototype-join-password-link.html`, `prototype-join-link-in-meeting.html`,
`prototype-host-muted.html`. Conclusions remain in `prototype-notes.md` §第四轮.

**Next skill:** `/to-tickets` to split this spec into tracer-bullet issues under `.scratch/webrtc_sfu_host_record/issues/`.
