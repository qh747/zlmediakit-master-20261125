# 10: The tracker's notes/ directory the tickets reference does not exist

**Status:** resolved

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

- [x] Either restore the three notes at their stated paths, or remove the references from the
      ticket instructions so future agents do not look for files that cannot exist.

## Comments

- 2026-11-29 filed by ticket 07 during implementation (see also ticket 07 Comments).
- 2026-11-29 编排者 resolved：根因是**笔记从未写入仓库**——探索子代理把产出写成了单文件
  `webrtc_sfu_go-CONTEXT.md`，落在会话 agent store（`/run/user/1000/cursor_agent_stores/
  d7a7ec81-…/files/`），编排者却按三个路径 `notes/{tdd,zlmediakit-code-map,pitfalls}.md`
  引用（章节号 §1–§9 与该单文件一致，文件拆分是记忆偏差）。修复：从 store 拷回并拆为
  三件套——`zlmediakit-code-map.md`（媒体面契约与 Risks，主体原样）、`tdd.md`（红→绿
  切片纪律）、`pitfalls.md`（工程流程坑，含 `*.mod` 吞 go.mod、count_log 双计、
  `[seat=1] source_switch` 子串红线）。已提交进 `feature/webrtc_sfu_go`，后续
  worktree 经 `git merge` 即可读到；票 05/06/08/09 的「ALSO READ FIRST」引用自此刻起生效。
