# 07: 自己信号格实测修复（返工票 04）

**Status:** ready-for-agent

**What to build:** 参会者列表里自己那格的信号质量实测仍灰。三件套修：匹配换最稳路径、杀 HTTP 缓存根因、清产物卫生。

**根因（探索已查实）**：实测时浏览器加载的是**源码树前端**（Go 信令按 sigConf.ini 直接分发仓库 www；`:9090` 旧 Debug 页无 `/ws` 入不了会，不是来源）。真因排序：
1. HTTP 启发式缓存——脚本引用无版本参数、Go FileServer 只发 Last-Modified 无 Cache-Control，修复前的 client.js 可被缓存数小时（头号嫌疑）；
2. stats 匹配脆弱——`outbound-rtp.mid`→`remote-inbound.localId` 两跳在旧引擎/部分浏览器缺字段则永远 unknown；
3. 入会头 ~10 秒灰是设计内（ZLM 首个 RR >5s + 5s tick）。
已排除「ZLM 不回 RTCP RR」（`WebRtcTransport.cpp:1518-1526` 每 ssrc >5s 回发）。

- [ ] `tickQuality` 自己段改用 `session.videoSender/audioSender.getStats()`（sender 域内直接含配好 localId 的 outbound+remote-inbound，绕开 mid 两跳），视频优先音频兜底；`sender.getStats` 不可用回落现有 `remoteInboundFor` 路径
- [ ] `quality.js` 新增纯函数：从 sender 域报告集挑 remote-inbound，判档仍走 `fromLossReport`——TDD 先写 `quality.test.js` 新用例红→绿
- [ ] Go 信令 FileServer 套中间件：`.html/.js/.css` 发 `Cache-Control: no-cache`（Last-Modified 再验证）——httptest 单测钉住（TDD）
- [ ] 产物卫生：重跑 cmake configure（Debug+Release）刷新两边 `www` 副本；本票记录 `file(COPY)` 仅 configure 时执行、合并不删除两条坑
- [ ] 票 04 文件尾记返工备注
- [ ] 验收口径写明：入会头 ~10 秒灰是设计内（首个 RR 未到），之后出档位

**验收：** 硬刷新入会，~10 秒后自己格出现档位（正常网络绿四格，弱网变黄/红）；`__sfuTestSidebar()` 的自己行 `data-quality` 非 unknown。

## Comments
