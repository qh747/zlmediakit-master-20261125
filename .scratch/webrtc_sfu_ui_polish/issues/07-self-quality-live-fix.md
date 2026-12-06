# 07: 自己信号格实测修复（返工票 04）

**Status:** done

**What to build:** 参会者列表里自己那格的信号质量实测仍灰。三件套修：匹配换最稳路径、杀 HTTP 缓存根因、清产物卫生。

**根因（探索已查实）**：实测时浏览器加载的是**源码树前端**（Go 信令按 sigConf.ini 直接分发仓库 www；`:9090` 旧 Debug 页无 `/ws` 入不了会，不是来源）。真因排序：
1. HTTP 启发式缓存——脚本引用无版本参数、Go FileServer 只发 Last-Modified 无 Cache-Control，修复前的 client.js 可被缓存数小时（头号嫌疑）；
2. stats 匹配脆弱——`outbound-rtp.mid`→`remote-inbound.localId` 两跳在旧引擎/部分浏览器缺字段则永远 unknown；
3. 入会头 ~10 秒灰是设计内（ZLM 首个 RR >5s + 5s tick）。
已排除「ZLM 不回 RTCP RR」（`WebRtcTransport.cpp:1518-1526` 每 ssrc >5s 回发）。

- [x] `tickQuality` 自己段改用 `session.videoSender/audioSender.getStats()`（sender 域内直接含配好 localId 的 outbound+remote-inbound，绕开 mid 两跳），视频优先音频兜底；`sender.getStats` 不可用回落现有 `remoteInboundFor` 路径；statsToArray 收敛三处 RTCStatsReport 转数组的重复
- [x] `quality.js` 新增 `remoteInboundOfSender` 纯函数——TDD：quality.test.js 新 4 用例红（函数未实现）→绿
- [x] Go 信令 FileServer 套 `noCacheFileServer` 中间件：`.html/.js/.css` 与根路径（http.FileServer 会把 /index.html 301 到 /，根路径才是页面真身）发 `Cache-Control: no-cache`——TDD：TestFrontendAssetsRevalidate 行为红（无头）→绿，调试中发现并修掉 301 重定向盲区
- [x] 产物卫生：cmake 重 configure（Debug+Release）刷新两边 `www` 副本，随全量验证执行；坑已记录：`file(COPY)` 仅 configure 阶段执行、合并不删除
- [x] 票 04 文件尾记返工备注
- [x] 验收口径：入会头 ~10 秒灰是设计内（ZLM 首个 RR >5s + 5s tick），硬刷新后 ~10 秒出档位

**验收：** 硬刷新入会，~10 秒后自己格出现档位（正常网络绿四格，弱网变黄/红）；`__sfuTestSidebar()` 的自己行 `data-quality` 非 unknown。

## Comments

**Chromium 实测（追加）：** chromium 159 的 remote-inbound 三次采样一致不带 packetsReceived，sender 域与两跳匹配拿到的报告只有 RR 块的 fractionLost（0..1）——`fromLossReport` 加兜底：累计字段缺失时退到该比例判档，阈值与入站同一套（fractionLost 正是票 10 修可信的字段）。TDD +4 用例，全套 106/106。

**首个 RR 的 poor 一闪（溯源关闭）：** 曾实测 t+10s 自己格一闪 poor（video fraction=255/256、累计=0）——根因在服务端 `getLostInterval` 无符号回绕，票 10 追加负差截断后 Release 产物复测 255 绝迹，t+10s 起 selfQ=good。验收达成：入会 ~10s 出档位、无瞬态红格。
