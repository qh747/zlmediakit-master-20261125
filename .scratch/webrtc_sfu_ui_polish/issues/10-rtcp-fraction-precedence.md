# 10: 修 RtcpContext 的 fractionLost 优先级 bug（C++ 顺手票）

**Status:** done

**What to build:** `src/Rtcp/RtcpContext.cpp:265` 的 `uint8_t(getLostInterval() << 8 / expected_interval)` 因 `<<` 优先级低于 `/`，实际算成 `lost << (8/expected)`——`expected>8` 时填的是**原始丢包数**、`expected≤8` 时乱移位，RR 报文块的 fraction 字段不是 RFC 3550 要求的 0~255 比例。这是浏览器 `remote-inbound-rtp.fractionLost` 的数据源头，任何依赖它的质量判断/码率自适应都在读错数。

修为显式括号 `(getLostInterval() << 8) / expected_interval`；实现时核对该行上下文是否已有 expected 为 0 的防护，没有则补。

- [x] 修复 `RtcpContext.cpp` 的优先级（显式 `(lost * 256) / expected`），零除防护核过（`if (expected_interval)` 原已有）；顺带补饱和：直接截断 uint8_t 时 100% 丢包（256）会回绕成 0，饱和到 255——8 位字段上限的推论（RFC 6.4.1 只给了 ×256 定点，饱和不在条文里，评审修正了原措辞）
- [x] 编译门禁：Debug 全量构建退出码 0、`release/linux/Debug/MediaServer` 在位；Debug www 副本同批刷新（新代码标记 ×6 确认）。Release 侧随收尾批处理刷新
- [x] 测试缝核查：`test_rtcp_nack` 在 CI 矩阵标注「尚未验证」、无活跃 RtcpContext 用例——按票面走编译+浏览器实测兜底
- [x] 票 07 备注留档：修后 fractionLost 变可信，将来可做 Firefox 等场景兜底判据

**验收：** 编译通过、产物在位；RR 的 fraction 字段语义恢复 RFC 3550（比例而非计数）。

## Comments

**优先级修复不充分（实测追加）：** 修复后浏览器实测首个视频 RR 仍报 fraction=255/256（自己格一闪 poor，累计丢包=0）。255 与 cumulative=0 并存指向 `getLostInterval` 的负差：重排/重传修正使累计 lost 回调（RFC 3550 允许），`lost - _last_lost` 无符号回绕成天文数字，经修复后的公式饱和到 255。旧优先级 bug 恰好把它挤成 0，掩盖了回绕——优先级修复让真值浮出，负差按 0 截断掐掉回绕，两处合成完整修复。

**排查插曲（留档防再犯）：** clamp 后首轮探针仍见 255，一度判「下溢理论推翻」——实为探针指向 `release/linux/Debug/MediaServer`（19:43 编译，不含 clamp），而 build 目录已切 Release、clamp 编进了 `release/linux/Release/MediaServer`（20:41）。改指 Release 产物复测：t+5/10/15s 采样 video fraction 0/0/0，selfQ=good，255 绝迹。

**波及面（评审补充留档）：** 负差截断同时改了 `src/Rtp/RtpProcess.cpp:351`（RtpProcess 继承 RtcpContextForRecv）的 RTP 代理丢包率：负差区间从回绕天文数字变为 0，方向与票面一致。该路径无活跃用例，随票面以编译+浏览器实测兜底。收尾时 Debug 产物已重编到含 clamp（20:57），两份产物的验收口径一致。
