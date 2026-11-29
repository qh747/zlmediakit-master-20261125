# 10: The tracker's notes/ directory the tickets reference does not exist

**Status:** needs-triage

**What to build:** Nothing yet — this is a discovered-vs-planned documentation gap for the
maintainer to resolve.

The implementation tickets instruct agents to read `.scratch/webrtc_sfu_go/notes/tdd.md`
(mandatory test-first loop), `notes/zlmediakit-code-map.md` (§2 whole-table binding, §3
delete_webrtc contract, §5 error envelope), and `notes/pitfalls.md` before any work. The
`notes/` directory does not exist anywhere in the repository: checked 2026-11-29 in the main
worktree and every ticket worktree; `.scratch/webrtc_sfu_go/` contains only `README.md`,
`spec.md` and `issues/`.

Impact on ticket 07: the contracts those notes were to carry had to be sourced from
`docs/webrtc_sfu/design.md` (§5.2 delete_webrtc DELETE-only with id+token and bare status-code
responses; §6.4 the token's origin; §6.2 seat_update shape) and the orchestrator's brief. The
TDD discipline was taken from the ticket instructions themselves. If ticket 09's e2e work or
later tickets also cite the notes, they will hit the same gap.

- [ ] Either restore the three notes at their stated paths, or remove the references from the
      ticket instructions so future agents do not look for files that cannot exist.

## Comments

- 2026-11-29 filed by ticket 07 during implementation (see also ticket 07 Comments).
