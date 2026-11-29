# 09: The contract with a real media plane is verified in CI

**Status:** ready-for-agent

**What to build:** The end-to-end proof that the Signaling Service and a real media plane agree, plus
the CI wiring that makes it run on every relevant change.

Everything before this ticket is verified against a fake that this repository wrote, so it proves
internal consistency and nothing more. The things that can still be wrong are precisely the ones the
fake cannot know: whether the media plane accepts a `mid` set with a hole in it, whether a real
transport accepts the pushed table, whether a Takeover actually replaced the source, and whether
downlink packets keep flowing after a Seat is rebound.

The `directProxy` distinction is not optional coverage. The two modes resolve the same tuple to
different objects, and one of them never registers the transport's own source at all — that
difference is the entire subject of the seat-resolution decision, and it cannot regress silently.

- [ ] A test gated on an environment variable naming a media-plane binary runs the full path: join, negotiate, bind, receive downlink packets, leave.
- [ ] The same suite passes with `directProxy` enabled and with it disabled.
- [ ] A Member joining a Room that already has a Member causes the existing Member to receive downlink packets from the newcomer's Seat.
- [ ] A Takeover produces exactly one reconcile source-switch log line for the affected Seat, and downlink packets keep increasing afterwards.
- [ ] A late publisher's Seat reports unresolved at join and resolved once the source registers.
- [ ] Rebinding without a declaration change produces no additional reconcile source-switch line.
- [ ] A `join` beyond capacity is rejected and the Room's membership is unchanged.
- [ ] The publish gate's rejection prevents a transport from being created.
- [ ] The suite fails with a clear message, not a hang, when the media-plane binary is absent and the gate variable is set.
- [ ] The existing SFU workflow runs the Go build, vet, unit tests, and this end-to-end suite in the same job as the media-plane build.
- [ ] The workflow triggers on changes to the Go sources and to the served front-end assets, and still has no path filter on pull requests.

**Blocked by:** 08 — the end-to-end assertions include the takeover behaviour, and 01 for the log line it asserts on.

## Comments

- 2026-11-29 票 01 已合入，日志字符串定稿：`[seat=<N>] reconcile source_switch rtp_id=<rtp_id>`
  （grep 用 `[seat=N] reconcile source_switch`）。计数注意：首次解析（late-publisher）也会打一条，
  接管断言要用差分或独立座位计数，见票 01 Comments 的语义边界。
