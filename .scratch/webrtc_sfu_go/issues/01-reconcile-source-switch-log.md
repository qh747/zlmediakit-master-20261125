# 01: Reconcile source switch is logged

**Status:** ready-for-agent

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
