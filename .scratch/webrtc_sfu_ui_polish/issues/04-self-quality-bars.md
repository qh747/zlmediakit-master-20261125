# 04: 参会者列表里自己的信号质量有真实统计

**Status:** done

**What to build:** 参会者列表里「自己」这一行的信号格不再是永远灰的 unknown，而是用本端 getStats 里上行流的 RTCP 反向报告（remote-inbound-rtp）算出的真实档位，与其他参会者同一套好/一般/差分档与配色。

对使用者可见的效果：自己网络变差（比如关掉 Wi-Fi 走弱网）时，名单里自己那格跟着变黄变红，与他人一致。

**根因（现状核实）：** `renderSidebar` 本地行硬编码 `quality:'unknown'`；`tickQuality` 只按座位下行 mid 找 inbound-rtp，自己的流是上行 outbound，永远没有自己的入站报告；后端从不发质量数据。

- [x] `quality.js` 新增纯函数 `remoteInboundFor(reports, outboundMid)`：经 outbound-rtp(mid) 的 localId 匹配 remote-inbound-rtp，mid 直配兜底
- [x] `quality.js` 新增 `fromRemoteInbound(report)`：与 fromInbound 共用 levelFromLoss（1%/5% 阈值 + 最少 20 包），判据一份不漂移
- [x] 模块头注释补齐：既有「远端必须用入站统计」的论证只覆盖远端窗格；自己以上行 RTCP 反向报告判
- [x] `tickQuality` 末尾补自己一段：从 `session.layout.mids` 取 `kind==='uplink'` 的 mid，视频优先音频兜底（镜像远端逻辑），判档存 `session.selfQualityLevel`
- [x] `renderSidebar` 本地行改读 `session.selfQualityLevel || 'unknown'`
- [x] 新增 `tests/js/quality.test.js`：TDD 红 9/9（函数未实现）→ 绿 9/9，devices.test.js 既有 19 用例不回归

**验收：** 单人入会 5 秒后自己那格有档位（正常网络为绿四格）；弱网下变黄/红；无报告时保持灰（unknown 而不是差）。

## Comments

- code-review（标准轴）：fromInbound 与 fromRemoteInbound 的判档守卫各写一份（仅注释异）。已收敛为单一 fromLossReport 实现、双名导出——「两个名字、一把尺子」，阈值永不随方向分叉。测试不变全过。
- 2026-12-06 返工：实测自己那格仍灰。根因不是「没实现」——浏览器加载的是源码树前端，头号嫌疑是 HTTP 启发式缓存了修复前的 client.js，其次是 mid 两跳匹配在部分引擎缺字段。返工见 [票 07](07-self-quality-live-fix.md)：sender 域统计优先 + no-cache 中间件 + 产物卫生。
