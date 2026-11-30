# 04: 入会屏、协商与本地预览

**Status:** done（媒体流转未验证，见下方说明）

**What to build:** 一个能打开、能填三项、能被服务端接纳并看到自己画面的页面。这是整条链路的第一次
贯通，也是浏览器接缝第一次落地。

对使用者可见的效果：访问服务托管的地址，填入房间名称、用户名称、房间口令，通过校验后进入会议屏，
看到自己那一路本地预览（静音回放）。

Blueprint：[prototype-notes.md](../prototype-notes.md) 的 A 变体（顶栏 + 胶片条）；入会屏按同一套
视觉语言实现。

**Blocked by:** 01, 02

- [x] 页面由信令服务同源托管，默认路径对应服务既有的静态目录配置
- [x] 入会屏三个输入框依次为房间名称、用户名称、房间口令
- [x] 校验规则与服务端一致：房间名与用户名只允许字母、数字、短横线、下划线；口令至少 4 位
- [x] 不合规时字段级提示，三项全合规之前提交按钮禁用
- [x] `join_reject` 的错误码各有文案：口令错、房间满员、用户已在房间中、报文非法
- [x] 服务端不可达或 WebSocket 断开时有可见提示，不是静默停在按钮上
- [x] `join_accept` 到达后按 Layout 建 transceiver（数量与 mid 与 Layout 逐一对应）
- [x] 按 Layout 建 negotiated datachannel（固定 id），即使本期还不使用它
- [x] 本地预览静音且不自动播放远端音频
- [x] 摄像头或麦克风权限被拒时仍以只听模式入会，并在界面上明确提示
- [x] 离开会议回到入会屏，保留上次填写的房间名称
- [x] 浏览器接缝落地：能在 CI 里启动页面、假摄像头与假麦克风、连上真实信令与真实 MediaServer
- [x] 接缝断言：错误口令停在入会屏且出现对应文案
- [x] 接缝断言：正确口令进入会议屏，且页面上存在恰好一个本地预览

实际落地的接缝断言比票面多四条（协商次数恒为 1、offer 的 mid 与 Layout 对应、权限被拒时
只听入会、空座位不出现窗格），都写进了 `docs/webrtc_sfu/design.md` §11 PR 5。

## Comments

### 2026-12-01 完成入会链路，媒体流转未验证

三个文件：`www/webrtc_sfu/index.html`、`style.css`、`client.js`。信令服务默认就把
`www/webrtc_sfu` 当静态目录（`internal/config` 的 `defaultWWW`），所以托管侧零改动。

**实测确认的两条浏览器事实，都影响了实现：**

1. **没有 track 的 `sendonly` transceiver 仍会生成带 `a=ssrc` 的 m-line。** 这决定了只听模式的
   写法：直接 `addTransceiver('video', {direction: 'sendonly'})` 即可，不需要伪造 track，也不
   需要把方向改成 `inactive`（后者会让媒体面把该 m-line 判成非活跃，上行整条失效）。
   媒体面 `RtcMedia::checkValid` 对 `sendonly` 要求 `a=ssrc` 非空，不满足会 CHECK 抛异常。
2. **空座位也会触发 `ontrack`，且 `track.muted` 初值为 `false`。** 我第一版用 `muted` 当
   「有人」的判据，单人房间出现了两个黑块。接缝断言抓到了它。正确判据只有 `seat_update` 的
   `user_id`，那是票 05 的职责，所以本期只留档 stream、不建窗格。

**offer 的实际形状**（`max_peers=2`，`negotiationCount=1`）：

```
mid=0 audio       sendonly  ssrc_lines=2
mid=1 video       sendonly  ssrc_lines=4
mid=2 video       recvonly  ssrc_lines=0
mid=3 audio       recvonly  ssrc_lines=0
mid=4 application —         ssrc_lines=0
```

mid 连续 0..4，与 Layout 的 `["0","1","2","3"]` 对应，多出的一条 `application` 正是 Lint
允许的那条（ADR 0005）。

**踩到的一个部署坑，已写进设计文档 §9.3。** 媒体面的 `[rtc] externIP` 不设置时，answer 里的
候选地址是 `1.0.0.127` 这种非法值（`SockUtil::get_local_ip` 读 `SIOCGIFCONF` 结果时的问题），
浏览器连不上，ICE 永远停在 `new`。表现为**入会成功、本地预览正常、无任何报错，但谁也看不到
谁**——最坏的一类失败，因为协商本身完全成功。实际部署必须显式写 `externIP`。

**未验证的部分，如实标注：媒体包是否真正流转。** Cursor 沙箱禁止浏览器绑定 UDP，headless
Chromium 在里面收集不到任何 ICE 候选（`iceGatheringState` 停在 `gathering`、候选列表为空，
已实测），ICE/DTLS 因此停在 `new`，`outbound-rtp` 与 `inbound-rtp` 的包数都是 0，媒体列表
为空。这不是代码问题，也无法在本环境里绕过。

因此票面「互看互听」这一条**没有通过**，需要在允许 UDP 的环境里人工验收。所有接缝断言都不
依赖媒体包，所以它们仍然有效。不把「入会成功」写成「互看互听通过」。

`test_web_frontend.py` 需要 Playwright 与一个 Chromium。CI 侧尚未接进
`linux_webrtc_sfu.yml`，因为 `requirements.txt` 里加 playwright 会连带要求每个 runner 下载
约 200 MB 的浏览器；接入方式（是否只用系统 chromium）留待 PR 6 一并决定。
