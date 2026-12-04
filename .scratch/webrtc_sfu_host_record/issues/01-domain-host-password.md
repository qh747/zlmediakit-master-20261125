# 01: Domain — Host / Host-muted / Room password

**What to build:** Shared vocabulary and an ADR so Room password belongs to the Room (not deployment ini), and Host / Host-muted are defined without colliding with 关掉 / 禁用.

**Blocked by:** None (can start immediately).

**Status:** claimed

- [ ] GLOSSARY defines **Host**, **Host-muted**, and Room-scoped password using project glossary format
- [ ] ADR (new or revised from ADR-0006) records that join auth uses per-Room password set by the creating Member’s token, and deployment `room_password` no longer gates joins
- [ ] Spec / later tickets can cite these terms without redefining them
