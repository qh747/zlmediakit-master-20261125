# 01: Domain — Host / Host-muted / Room password

**What to build:** Shared vocabulary and an ADR so Room password belongs to the Room (not deployment ini), and Host / Host-muted are defined without colliding with 关掉 / 禁用.

**Blocked by:** None (can start immediately).

**Status:** resolved

- [x] GLOSSARY defines **Host**, **Host-muted**, and Room-scoped password using project glossary format
- [x] ADR (new or revised from ADR-0006) records that join auth uses per-Room password set by the creating Member’s token, and deployment `room_password` no longer gates joins
- [x] Spec / later tickets can cite these terms without redefining them

## Answer

GLOSSARY.md 增加 **Host**、**Host-muted**、**Room password**，避开已有的「关掉 / 禁用」。入会口令归房间写在 ADR-0008；ADR-0006 仍表示进程配置只读 `sigConf.ini`，并改指向 0008，不再把房间口令当成 ini 门槛。

提交 `46914bcb`（`feature/webrtc-sfu-host-record-01`），已快进合入 `feature/webrtc-sfu-host-record`。文件：`GLOSSARY.md`、`docs/adr/0006-signaling-config-file.md`、`docs/adr/0008-room-password-owned-by-room.md`。纯文档，没有可执行的失败测试。
