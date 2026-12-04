# 02: Room password + join UX + in-meeting invite link

**What to build:** Creating a Room sets its password from the join token (4–32 `[A-Za-z0-9]`, non-empty). Later joiners must match or get `AUTH_FAILED`. Join form has a password eye, placeholder「字母或数字」, unchanged「加入会议」button, and no room link. In meeting, the top-bar「链接」button copies `?room=&token=` to the clipboard on the first click (no popover, no second「复制」button); pasted URLs prefill room and password with username blank. Theme-coloured copy toast is fine.

**Blocked by:** 01

**Status:** resolved

- [x] First successful join creates Room password from token; wrong/missing token on later join → `AUTH_FAILED`
- [x] Empty or invalid charset/length tokens rejected for Room create; concurrent create of same `room_id` serializes (second authenticates against winner)
- [x] Deployment-wide ini `room_password` no longer gates joins
- [x] Join: eye toggles visibility; placeholder「字母或数字」; no invite link on join screen; submit button look/placement unchanged
- [x] Meeting: top-bar「链接」copies the invite URL on click (no popover); URL prefill leaves username empty
- [x] Signaling-side behaviour covered at the WebSocket + fake media-plane seam

## Answer

建会时的 token 成为该 Room 的口令（`[A-Za-z0-9]`，4–32）。后来的入会和 Takeover 对不上得到 `AUTH_FAILED`，错口令与空口令的拒绝相同。同一 `room_id` 并发创建在 registry 锁里串行，后到的用先写下的口令校验。`sigConf.ini` 的 `room_password` 不再挡入会。

入会屏有口令眼睛，placeholder 是「字母或数字」，没有邀请链接，「加入会议」按钮位置不变。`?room=&token=` 预填房间和口令，用户名为空。会中顶栏「链接」点击即把邀请 URL 写入剪贴板，成功用会议 toast；没有弹出层，也没有第二个「复制」按钮。

提交 `151baa12`、`b4d29dba`、`6c9d2c8c`、`5bff8d03`，与 Host 的合并是 `a432a425`。`go test ./internal/sfu/ ./internal/room/ ./internal/config/` 在合并后通过。已快进合入 `feature/webrtc-sfu-host-record`。
