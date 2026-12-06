# 10: 修 RtcpContext 的 fractionLost 优先级 bug（C++ 顺手票）

**Status:** ready-for-agent

**What to build:** `src/Rtcp/RtcpContext.cpp:265` 的 `uint8_t(getLostInterval() << 8 / expected_interval)` 因 `<<` 优先级低于 `/`，实际算成 `lost << (8/expected)`——`expected>8` 时填的是**原始丢包数**、`expected≤8` 时乱移位，RR 报文块的 fraction 字段不是 RFC 3550 要求的 0~255 比例。这是浏览器 `remote-inbound-rtp.fractionLost` 的数据源头，任何依赖它的质量判断/码率自适应都在读错数。

修为显式括号 `(getLostInterval() << 8) / expected_interval`；实现时核对该行上下文是否已有 expected 为 0 的防护，没有则补。

- [ ] 修复 `RtcpContext.cpp:265` 优先级并核对零除防护
- [ ] 编译门禁（`cmake --build` 退出码 0 + `release/linux/*/MediaServer` 在位）——动 C++ 后必须过
- [ ] 若 `src/Rtcp` 有现成测试缝（查 tests/ 的 rtcp 相关用例）补一条 fraction 断言；没有则说明并靠编译+浏览器实测兜底
- [ ] 票 07 备注留档：修后 fractionLost 变可信，将来可做 Firefox 等场景兜底判据

**验收：** 编译通过、产物在位；RR 的 fraction 字段语义恢复 RFC 3550（比例而非计数）。

## Comments
