# 01: Reconcile source switch is logged

**Status:** resolved

**What to build:** When a Seat's resolved `MediaSource` instance is replaced by a different object
during reconciliation, the media plane emits one warn-level log line naming the Seat. Today that
substitution happens silently, so a Takeover — which necessarily replaces the source, because the
old transport's destruction destroys the old `MediaSource` — leaves no trace in the log. Without the
line, proving a Takeover actually rebound the Seat requires reading `webrtc_sfu_info` ssrc values or
watching packet counters grow, which is indirect and racy.

The line must be distinguishable from the existing source-switch line. Existing integration tests
count occurrences of the substring `[seat=1] source_switch`, so a reconcile line sharing that prefix
would silently inflate their counts. Use a distinct prefix.

- [ ] A Seat whose resolved source instance is replaced during reconciliation emits exactly one log line, and the line identifies the Seat.
- [ ] The line's prefix is not a superstring-compatible match for the prefix existing integration tests count.
- [ ] A Seat whose source is re-resolved to the *same* instance emits no such line.
- [ ] Source deregistration alone (no replacement) emits no such line.
- [ ] No behavioural change: the existing `tests/integration/test_webrtc_sfu.py` and `test_webrtc_sfu_dtls.py` pass with their current assertions unmodified, including under `--rtsp-direct-proxy 0`.

**Blocked by:** None (can start immediately).

## Comments

- 2026-11-29 resolved：`ef6b1bcf`（`feat(sfu): 对账换源实例时打印点名座位的 reconcile source_switch 日志`）
  经 `11696169` 合入 `feature/webrtc_sfu_go`。日志定稿为 `[seat=<N>] reconcile source_switch rtp_id=<rtp_id>`
  （`WebRtcSfuTransport.cpp:424`）。5 条验收全过：新增 `run_reconcile_source_switch` 场景覆盖换实例
  恰一条 / 同实例不打 / 仅注销不打，既有 `test_webrtc_sfu.py` 与 `test_webrtc_sfu_dtls.py`
  （`--rtsp-direct-proxy 0/1`）三套全绿且既有断言零改动。
- **语义边界（票 09 必读）**：日志落在既有 `src.get() != current.get()` 分支内，`current` 为空的
  **首次解析**（late-publisher 路径）同样会打一条——接管时注销事件先清解析缓存，新实例到达时
  与首次解析不可区分。票 09 的「接管恰好一条」断言必须分场景计数（接管前后差分或独立座位），
  不能拿全量计数当基线。旧拼写 `source_switch (reconcile)` 已废止（会被 `count_log` 子串吞掉）。
