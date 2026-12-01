# 06: 麦克风、摄像头与三档分辨率

**Status:** done

**What to build:** 会议页顶栏的媒体控制：静音、关摄像头、以及按设备能力裁剪的三档分辨率。

对使用者可见的效果：随时静音与关掉摄像头，关掉后看到头像占位而不是冻结帧；分辨率能在 480p/720p/1080p
之间切换，选不到摄像头不支持的档位；整个过程中连接不闪断、别人那边不黑屏。

Blueprint：[prototype-notes.md](../prototype-notes.md) 记录了为什么必须用 `replaceTrack` 而非
`applyConstraints`。

**Blocked by:** 05

- [x] 静音与关摄像头通过启用/停用轨道实现，不产生任何 SDP 变更
- [x] 关摄像头后本地窗格显示头像占位，不显示最后一帧
- [x] 静音状态显示在自己的窗格上
- [x] 三档分辨率在会议页可见，顺序为 480p、720p、1080p
- [x] 入会时探测一次设备能力，据此裁剪可选档位
- [x] 实际不支持 1080p 时不出现该选项；不支持 720p 时只剩 480p
- [x] 默认落在 720p，不支持时回落到 480p
- [x] 会中切换档位走重新取流 + `replaceTrack`，切换期间连接不断
- [x] 切换后旧轨道被停止，摄像头指示不残留
- [x] 切换失败（例如摄像头被占用）时保留原档位并给出可见提示，不静默失败
- [x] 接缝断言：切换档位前后协商次数不增长
- [x] 接缝断言：静音与关摄像头前后协商次数不增长
- [x] 接缝断言：切换后单帧画面尺寸符合所选档位的长边

## 实现

`www/webrtc_sfu/index.html` 顶栏加了档位下拉、麦克风键、摄像头键；`style.css` 加 `.meeting-btn.on`、
`.meeting-field`、`.meeting-select`、`.meeting-toast`、`.tile-badge`。`client.js` 新增媒体采集与
控制一节：`TIERS`、`probeTiers`、`videoConstraintsFor`、`acquireTierVideo`、`tierDelivered`、
`setMicEnabled`、`setCamEnabled`、`swapVideoTrack`、`applyTier`、`rollbackTier`、`renderMediaControls`、
`renderLocalTile`。

## 踩到的三个坑

**1. 切档必须「先停旧轨」，与常识相反。** 同一台摄像头同时只能交付一路流。旧 720p 轨活着时
请求 1920×1080，硬件把它降级成 1280×720；先 `stop()` 旧轨再请求才拿到 1920×1080。实测确认。
所以顺序是「停旧轨 → 取新流 → `replaceTrack`」，取流失败时按原档位重新取一次作为回滚。

回滚路径自己也要重画窗格：成功路径的重画在 `applyTier` 里，回滚不经过它。漏掉这一步时轨是
`live` 而 video 元素仍挂着已 `ended` 的旧 `srcObject`，看起来像摄像头坏了。

**2. 档位裁剪不能用 `getSettings()`。** 默认流是 640×480，用它判断会把一台支持 4K 的摄像头判成
只支持 480p。只能用 `getCapabilities().height.max`。同理，入会时不加约束取流会让 640×480 冒充
720p，所以入会就按默认档位的 `ideal` 取，失败再退回无约束。

**3. 关摄像头只置 `enabled = false` 是错的，而且界面断言看不出。** 置 false 继续发空帧，别人
窗格冻在最后一帧。但关掉之后 video 元素的 `srcObject` 本来就是空的，所有界面断言都照样通过
（反向验证时确认过）。「释放设备」这一条必须查会话里的 `videoTrack.readyState`。

另外两处小坑：`localStream` 换成只有视频的新流会丢掉音轨，退会时停不到麦克风，指示灯一直亮，
所以要从「当前音轨 + 当前视频轨」重建；`renderLocalTile` 早先写 `grid.textContent = ''`，一次
静音就把所有远端窗格拆了。

## 测试钩子

`window.__sfuTestMediaState()` 返回 `micOn`、`camOn`、`tier`、`tiers`、`audioTrack`、
`videoTrack` 的 `readyState`。存在的原因：关摄像头之后 DOM 上看不出轨是 stop 了还是 disable 了。

`window.__sfuTestRemoteStream(mid, stream)` 现在会锁住该 mid，之后真实 `ontrack` 不再覆盖。原因：
票 05 的「只有音频轨时保持占位」断言会被晚到的真实 track 覆盖，实测 1/3 概率失败。

## 反向验证

五条断言各破坏一次确认能失败：静音改 `replaceTrack(null)` 后「禁轨而非摘轨」失败；关摄像头只置
`enabled = false` 后「释放设备」失败（`videoTrack: 'live'`）；切档不停旧轨后尺寸断言超时；破坏
窗格复用与 `resolved` 隐藏 video 的两条见票 05。

`test_web_frontend.py` 连跑四次全过（18 条断言）。
