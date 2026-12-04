# 02: Room password + join UX + in-meeting invite link

**What to build:** Creating a Room sets its password from the join token (4–32 `[A-Za-z0-9]`, non-empty). Later joiners must match or get `AUTH_FAILED`. Join form has a password eye, placeholder「字母或数字」, unchanged「加入会议」button, and no room link. In meeting, the top-bar「链接」button copies `?room=&token=` to the clipboard on the first click (no popover, no second「复制」button); pasted URLs prefill room and password with username blank. Theme-coloured copy toast is fine.

**Blocked by:** 01

**Status:** claimed

- [ ] First successful join creates Room password from token; wrong/missing token on later join → `AUTH_FAILED`
- [ ] Empty or invalid charset/length tokens rejected for Room create; concurrent create of same `room_id` serializes (second authenticates against winner)
- [ ] Deployment-wide ini `room_password` no longer gates joins
- [ ] Join: eye toggles visibility; placeholder「字母或数字」; no invite link on join screen; submit button look/placement unchanged
- [ ] Meeting: top-bar「链接」copies the invite URL on click (no popover); URL prefill leaves username empty
- [ ] Signaling-side behaviour covered at the WebSocket + fake media-plane seam
