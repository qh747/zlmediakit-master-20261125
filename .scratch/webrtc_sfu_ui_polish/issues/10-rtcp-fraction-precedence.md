# 10: 修 RtcpContext 的 fractionLost 优先级 bug（C++ 顺手票）

**Status:** done

**What to build:** `src/Rtcp/RtcpContext.cpp:265` 的 `uint8_t(getLostInterval() << 8 / expected_interval)` 因 `<<` 优先级低于 `/`，实际算成 `lost << (8/expected)`——`expected>8` 时填的是**原始丢包数**、`expected≤8` 时乱移位，RR 报文块的 fraction 字段不是 RFC 3550 要求的 0~255 比例。这是浏览器 `remote-inbound-rtp.fractionLost` 的数据源头，任何依赖它的质量判断/码率自适应都在读错数。

修为显式括号 `(getLostInterval() << 8) / expected_interval`；实现时核对该行上下文是否已有 expected 为 0 的防护，没有则补。

- [x] 修复 `RtcpContext.cpp` 的优先级（显式 `(lost * 256) / expected`），零除防护核过（`if (expected_interval)` 原已有）；顺带补饱和：直接截断 uint8_t 时 100% 丢包（256）会回绕成 0，按 RFC 6.4.1 语义饱和到 255
- [x] 编译门禁：Debug 全量构建退出码 0、`release/linux/Debug/MediaServer` 在位；Debug www 副本同批刷新（新代码标记 ×6 确认）。Release 侧随收尾批处理刷新
- [x] 测试缝核查：`test_rtcp_nack` 在 CI 矩阵标注「尚未验证」、无活跃 RtcpContext 用例——按票面走编译+浏览器实测兜底
- [x] 票 07 备注留档：修后 fractionLost 变可信，将来可做 Firefox 等场景兜底判据

**验收：** 编译通过、产物在位；RR 的 fraction 字段语义恢复 RFC 3550（比例而非计数）。

## Comments
