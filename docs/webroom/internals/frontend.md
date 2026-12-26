# 会议页的渲染、媒体与聊天

会议页是 `www/webroom/` 里的一张静态页。它用一条 WebSocket 完成入会和协商，用 `seat_update` 画 Tile，用一条协商好的 DataChannel 聊天。WebSocket 方法与错误码的完整字段见 [信令协议](../reference/signaling-protocol.md)。一次协商为什么能换座，见 [架构](../overview/architecture.md) 和 [ADR 0001](../../adr/0001-single-transport-webroom.md)。术语以仓库根目录的 [GLOSSARY.md](../../../GLOSSARY.md) 为准。

`client.js` 开头的设计约束来自 [架构](../overview/architecture.md)「入会」与 [ADR 0005](../../adr/0005-contiguous-mid-layout.md)。`www/webroom/js/client.js:4`

## 文件各管一块

脚本按 `index.html` 末尾的顺序加载（`www/webroom/index.html` 末尾的脚本标签）。

- `index.html` 是入会屏和会议屏的壳。
- `css/style.css` 是全部视觉规则。
- `js/layout.js` 算网格、Pin、共享期间的视图结果（大窗、底条、是否两人小窗、视图开关）和大窗按画面比例的收缩几何，挂在 `window.WebRoomLayout`。
- `js/chat.js` 解析聊天帧和状态帧，挂在 `window.WebRoomChat`。
- `js/speech.js` 用本地 RMS 判断谁在说话，挂在 `window.WebRoomSpeech`。它不推动大窗。
- `js/devices.js` 记住设备并生成 `getUserMedia` 约束，挂在 `window.WebRoomDevices`。
- `js/quality.js` 把丢包分成档，挂在 `window.WebRoomQuality`。
- `js/share-view.js` 负责共享画面的真全屏、缩放平移和触屏手势，挂在 `window.WebRoomShareView`。纯函数（contain 画面尺寸、平移钳制、倍率夹紧、滚轮 `deltaMode` 归一、全屏前缀选择）可在 Node 单测；运行时读写共享格上的倍率与平移，并请求浏览器全屏。
- `js/client.js` 碰 WebSocket、`getUserMedia`、`getDisplayMedia`、`RTCPeerConnection` 和会议页其余 DOM。共享用第二条短命 `RTCPeerConnection`，会议连接只有一条。共享格、悬浮层按钮和网页全屏仍由它创建；真全屏失败时它接手网页全屏兜底。
- `assets/logo.png` 与 `assets/logo.ico` 是标记和 favicon。

## 入会只开一条 WebSocket

先看到的是 `#join-screen`。房间名和用户名必须匹配 `/^[A-Za-z0-9_-]+$/`。口令必须匹配 `/^[A-Za-z0-9]+$/`，长度 4 到 32。三项都过，`#join-submit` 才可点（`www/webroom/js/client.js` 的 `ID_PATTERN` 与 `TOKEN_PATTERN`）。

地址栏只读 `room` 和 `token`，用来预填房间和口令。有这两个参数时，「用户名称」填入形如 `kqm-4821` 的随机 `userId`（三位小写字母、`-`、四位数字），可以改。页面不会因此自动入会。

连接地址是 `ws://<location.host>/ws`，HTTPS 页面用 `wss://`。路径上没有查询串（`www/webroom/js/client.js` 的 `connect`）。

套接字一打开就发送这一帧。

```json
{"method":"join","room_id":"<room>","user_id":"<user>","token":"<token>"}
```

`www/webroom/js/client.js` 的 `connect` 里 `ws.onopen` 发送这一帧

连接一直没建立，10 秒后提示「连接信令服务超时，请确认服务已启动后重试」，放开加入按钮，并拆掉这次会话。连接一建立就重新计 10 秒；这段里还没有 `join_accept`，同样超时。收到 `join_accept`、`join_reject`，或套接字出错、断开，都拆掉这只闹钟。`CONNECT_TIMEOUT_MS` 是 `10000`。`www/webroom/js/client.js:50`

收到 `join_accept` 之后套接字断开（含还在等设备授权、offer 还没完成）都回到入会屏，文案是「与信令服务的连接已断开」。房间名和用户名留着，口令清掉。页面不会自动重连。`join_accept` 之前的断开仍是连接错误或超时，不进这条退会。`www/webroom/js/client.js` 的 `connect` 里 `ws.onclose`

`error` 帧按处境分处。协商完成之前（还没收到 `join_accept`，或已收到但 offer 还没协商完）的普通主连接错误都退回入会屏：offer 被拒、媒体面入会失败都只回这一帧、连接不关，状态行是 `rejectText` 按错误码给出的固定中文，按钮随表单复位，改完就能再试——不会停在「正在进入会议…」遮罩后面只剩一条会消失的 toast，也不会把人留在会议屏上、按钮停在灰的。协商已完成的 `error` 是会中失败（转让被拒、录制被拒、共享被拒），toast 是同一句固定中文，不退会。共享事务的 error 帧用 `transaction_id` 区分：当前未确认的 `share_start` 事务失败时只清理这一次本地共享事务尝试并 toast，`share_stop` 事务失败只清停止等待并 toast；带 `share-start-` / `share-stop-` 前缀或不带当前尝试、以及协商完成前任何带 `transaction_id` 的共享错误（会议主 offer 本身不带 `transaction_id`）都只 toast，不拆掉正在进行的共享、不按入会失败退会，即使 `joined` 或 `negotiated` 还不是 true 也留在会议屏。`SHARE_BUSY` 也只有 `transaction_id` 与当前未确认 `share_start` 相同的错误才撤回这次尝试；其他 `SHARE_BUSY`（用其他事务号绕过界面重复开始、已确认共享收到重复开始拒绝）只提示，不改本地画面、共享 PC 或待应答事务，已确认的共享保持本地画面与按钮状态。录共享的 `record_start` 带 `share-record-<n>`，它的 `RECORDING_GATE` 用共享专用文案，其余录制拒绝仍按错误码显示。共享相关错误文案（`SHARE_BUSY`「已经有人在共享」、`NOT_SHARING`「对方没有在共享」、`INVALID_ARGUMENT`「共享请求无效，请重试」、`BAD_LAYOUT`/`BAD_DIRECTION`「共享连接参数不正确」、`ZLM_ERROR`）都使用会议里的话，不落到默认「入会失败：」前缀。帧里的 `reason` 只进浏览器控制台，并且 `secret`、`hook_secret` 的查询值已换成 `redacted`。`www/webroom/js/client.js` 的 `handleSignal` 的 `error` 分支

`join_reject` 的中文由 `rejectText` 给出。已映射的码包括 `AUTH_FAILED`、`ROOM_FULL`、`NOT_HOST`、`RECORDING_BUSY`、`RECORDING_GATE`、`RECORDING_DISABLED`、`LEAVE_BLOCKED`、`INVALID_ARGUMENT`、`BAD_LAYOUT`、`BAD_DIRECTION`、`ZLM_ERROR`、`SHARE_BUSY`、`NOT_SHARING`。`DUPLICATE_USER` 和 `ROOM_NOT_FOUND` 故意没有文案。口令正确时同一 `user_id` 走 Takeover。房间没了就关套接字。`www/webroom/js/client.js` 的 `rejectText`

邀请链接是当前页去掉原有查询串之后，只带 `room` 和 `token`。打开后「用户名称」是一条随机 `userId`，可以改，不自动入会。

## 一次协商定到散会

`startMeeting` 只建一条 `RTCPeerConnection`，`iceServers` 来自 `join_accept.ice_servers`。此后换座、静音、关摄像头、换分辨率都不再产生 SDP。`www/webroom/js/client.js` 的 `startMeeting`

顺序固定为下面五步。

1. `createDataChannel('chat', { negotiated: true, id: 0 })`。这条通道必须先建，offer 里的 application m-line 才排在最前。
2. `captureLocalMedia()` 取本地轨。
3. 按 `accept.layout.mids` 的数组顺序 `addTransceiver`。浏览器按这个顺序分配连续 `mid`。上行 `sendonly` 带真实轨。下行用 Layout 里的 `direction`，不带轨。尾部 Share Slot 也按 `recvonly` 建两条 transceiver；它的 `seat_id` 是 `null`，不会出现在 `seat_update.seats` 里，也不会建 Tile。上行的 audio sender 和 video sender 在创建时按类型留下，后面不准再搜 transceiver 列表。
4. `createOffer`，`setLocalDescription`，立刻发送 `{ "method": "offer", "sdp": ... }`。
5. 收到 `answer` 后 `setRemoteDescription`，然后把 `session.negotiated` 设为 true。失败则离开会议。

`window.__webroomNegotiationCount` 在这次 offer 之后加一。正常开会它停在 1。代码里没有 `onnegotiationneeded`，也不调用 `addIceCandidate`。

静音用 `track.enabled`。换分辨率和重开摄像头用 `replaceTrack`。禁止 `removeTrack` 和 `replaceTrack(null)`，否则那条 m-line 会被标成 inactive。`www/webroom/js/client.js` 的 `swapVideoTrack`

## seat_update 画 Tile

没有名为 `layout` 的信令帧。`join_accept.layout.mids` 只用来建 transceiver。画面由 `seat_update` 驱动。`www/webroom/js/client.js` 的 `renderSeats`

`seat_update` 是除你以外的整房快照，不是增量。处理时做这些事。

- `host_user_id` 交给 `applyHostUserID`。已经有过 Host、然后 Host 变成你时，toast 写「你已成为会议主持人」。你一进会就是 Host 时不提示。
- `recording_user_id` 只出现在 Host 的快照里，缺省表示没在录。录 Share 时它仍是共享者的 `user_id`。`recording_share` 也只在 Host 帧为 true 时出现，表示录制槽指向当前 Share Source；非 Host 的帧这两个字段与 `record_file` 都没有。
- `share_user_id` 与 `share_resolved` 交给共享状态处理：共享者从无到有或换成别人时清掉原来的 Member Pin，把大窗交给 Share（`session.pinned = 'share'`，不指向任何 Member）；同一个共享者后续快照不改当前 Pin；共享结束（`share_user_id` 变空，包括共享者离开或 Takeover）清掉 Pin、移除共享画面节点与隐藏 audio、清掉徽标；共享 `video` 与隐藏 `audio` 的 `srcObject` 摘掉，Share Slot 接收轨仍留在 `session.remoteStreams`。`pinnedOnShareChange` 算这几种转移。`share_resolved` 驱动占位文案与共享画面显隐。共享者自己的本地捕获进行中时，服务端旧共享的迟到快照不得撤回本地预览或覆盖本次开始；刚发过 `share_stop` 时，旧共享还在飞的自身快照被忽略，直到空共享或新共享者确认。
- `seats` 交给 `renderSeats`。有 `record_file` 时再交给 `showRecordTray`。

Tile 以 `seat_id` 为键，存在 `session.tiles`。没有 `user_id` 的座位不建 Tile。换人时清掉该 Tile 的 `srcObject`、音频和分析器。第一次有人坐下不清，这样更早到达的 `ontrack` 画面还在。`seat.resolved === true` 时用缓存的流再挂一次，因为同一条轨不会再次 `ontrack`。`www/webroom/js/client.js` 的 `renderSeats`

`paintTile` 决定出画面还是占位。视频轨在、且该 Occupant 不在 `session.videoMuted` 里，才出画面。否则出首字母。`resolved` 为 false 且对方没有报告关摄像头时，提示「接入中」。已经 resolved 但还没有画面时，提示「等待画面」。`www/webroom/js/client.js` 的 `paintTile`

`ontrack` 进 `bindRemoteTrack`。每个 `mid` 只保存 `new MediaStream([event.track])`。BUNDLE 下多次 `ontrack` 常常共用同一个 `event.streams[0]`。若把整袋存下来，多个 Tile 会播同一条轨，Host-muted 的黑画布会把旁边的窗一起涂黑。空座位也会 `ontrack`，但不会因此创建 Tile。`www/webroom/js/client.js` 的 `bindRemoteTrack`

本地预览是 `.tile.mirrored`，`data-mid="local"`，`<video>` 始终 `muted`。名字后缀是「（本地预览）」。

竖屏画面（高大于宽）在窗格里完整显示。`syncTileOrientation` 读 `<video>` 的 `videoWidth` / `videoHeight`，高大于宽时在 Tile 上打 `portrait` 标记，CSS 据此把画面换成 `object-fit: contain`：窗格仍是 16:9，整幅画面站在正中，左右留边用的是窗格自己的深色底（与窗格背景同一个 `--tile` 值，留边与窗格浑然一体）。不带标记的窗格保持 `object-fit: cover` 填满：4:3 这类横屏画面照旧；第一帧之前两个尺寸都是 0、比较为假，同样不判定。网格、底部小窗行、两人小窗与本地预览用同一条规则，窗格搬到哪里都一样；共享格本来就用 `contain`，不经过这条路径。固有尺寸变化时重算：远端 `<video>` 建一次用到底，`watchTileVideoSize` 出生时挂的 `resize` 与 `loadedmetadata` 监听跟随一生；本地预览每次重绘都换新元素，监听在 `renderLocalTile` 里每次重挂；换流与座位换人时事件不保证派发（清空 `srcObject` 就不派发 `resize`），`paintTile` 与换人分支再按当前尺寸直接算一次。`www/webroom/js/client.js` 的 `syncTileOrientation`

信号格来自 `quality.js`。远端按 `mid` 对 `inbound-rtp`，不按 m-line 下标。本地格读 `RTCRtpSender.getStats()`。不足 20 个包保持「连接未知」，不标成差；`packetsLost` 缺失退 `fractionLost` 比例，比例也缺就「连接未知」，不把字段缺失当零丢包画良好。

说话只给远端 Tile 加 `is-speaking`。你自己不采样。已报告 `audio_muted` 的人不画环。大窗不会跟着说话的人移动。`speech.js` 里的 `highlight` 只挂在 `window.__webroomTestSpeech` 上。

## 屏幕共享

底栏在摄像头按钮后多一个「共享屏幕」按钮 `#btn-share`。图标是投射波（左下开口的屏幕外壳加三条波束 `/path`），文字开关关闭时 `.meeting-btn-text` 隐藏，但 `aria-label` 与 `title` 始终是「共享屏幕」。共享中图标换成底栏专用的 16×16 描边圆角方块 `UI_ICONS.stopDock`（比悬停轨的 14px `UI_ICONS.stop` 更大，与底栏其它 16px 图标同尺寸），按钮加 `.live` 显示绿色，文字、`aria-label` 和 `title` 都变成「停止共享」。底栏的其他按钮（麦克风、摄像头、麦克风设备、摄像头设备、分辨率）和顶栏按钮都带原生 `title` 悬浮提示；麦克风、摄像头、共享屏幕与文字按钮的文案随状态更新（如「关闭麦克风 / 打开麦克风」）。

共享状态全部在页面会话里：`session.iceServers` 来自 `join_accept`，`shareUserID`/`shareResolved` 来自 `seat_update`，本地还有 `sharePc`、`shareStream`/`shareVideoTrack`/`shareAudioTrack`/`shareVideoSender`、共享事务 `shareTxn`/`shareStopTxn` 与计时器、独立的 `shareTile` 和隐藏 `<audio data-share-audio>` 节点。`effectiveShareOwner()` 在本地捕获进行时返回自己，否则返回服务端的 `shareUserID`；「自己正在共享」的判断统一走 `isOwnShareActive()`。共享画面的缩放平移状态也挂在 `shareTile` 上（`zoomScale`/`zoomX`/`zoomY` 与手势草稿），`session.shareZoomFor` 记这份状态属于哪位共享者，换共享者、共享结束或新共享开始时清零。

开始共享要求已经入会且会议连接协商完成：还没入会或连接还没协商完时直接 toast「共享请求无效，请重试」，不取屏幕、不调用 `getDisplayMedia`，也不把页面退回入会屏。先检查当前是否已有别人的共享或正在开始：已有别人的共享时直接 toast「已经有人在共享」，不调用 `getDisplayMedia`；自己已经在共享时按钮就是停止。页面不知道槽已被占用（例如快照还没到）时照常发 `share_start`，服务端回 `SHARE_BUSY` 后同样 toast「已经有人在共享」，只清理这一次未确认的本地尝试，会议与自己的摄像头/麦克风继续。真正开始时调用 `getDisplayMedia`，视频约束只把帧率收在 `15fps`（`ideal` 与 `max`），不请求宽高：屏幕采集的宽高约束只会等比降采样、绝不上采样，留着会把原画在采集端就压小。请求同时带 `selfBrowserSurface: 'exclude'`、`surfaceSwitching: 'include'`、`systemAudio: 'include'` 并请求 `audio: true`；浏览器拒绝带声音请求且不是用户取消时退回 `audio: false` 的纯视频请求，视频约束不变。捕获后的 `videoTrack` 设置 `contentHint = 'detail'`，并尝试 `applyConstraints({ frameRate: { min: 5, max: 15 } })`，同步抛错或 Promise 被拒都只记控制台、不中断共享。采集端不再检查或告警宽高；`getSettings()` 的实际采集尺寸只用于给不支持绝对上限的浏览器计算等比回退倍数。`NotAllowedError` 与 `AbortError` 表示用户取消选择器，静默返回，不提示也不改会议状态。

捕获成功后本地预览立即出现，不等服务端应答：共享画面节点 `.tile.share-tile[data-mid="share"]` 独立于 `session.tiles`，远端与本地共用这一个节点，视频 `muted`、不镜像、`object-fit: contain`。随后建第二条 `RTCPeerConnection`，复用 `session.iceServers`，无 DataChannel，依次添加一条视频 `sendonly` 与零或一条音频 `sendonly` 轨；共享视频 sender 单独设编码参数，宽高与码率跟 `session.shareTier` 指向的档位走（`SHARE_TIERS` 三档：高清 1280×720 / 1.2Mbps、超清 1920×1080 / 2.5Mbps（默认）、原画不设分辨率封顶 / 6Mbps）：`degradationPreference = 'maintain-resolution'`、有上限档位写 `encodings[0].scaleResolutionDownTo = { maxWidth: 档位宽, maxHeight: 档位高 }`、`encodings[0].maxBitrate = 档位码率`、`encodings[0].maxFramerate = 15`，并附带 `encodings[0].scaleResolutionDownBy = max(实际采集宽/档位宽, 实际采集高/档位高, 1)` 作为不支持 `scaleResolutionDownTo` 的浏览器回退；原画没有分辨率封顶，显式删掉 `scaleResolutionDownTo`（不能只是不赋值，否则 `getParameters()` 里的旧封顶会随 `setParameters` 原样写回），`scaleResolutionDownBy` 恒为 1。支持绝对上限的浏览器按规格忽略 `scaleResolutionDownBy`，所以编码大小不依赖首帧前 `getSettings()` 报出的采集尺寸。这组参数在 `addTransceiver` 之后调用一次、`share_answer` 应用成功后再补一次；`encodings` 为空或 `setParameters` 被拒只记控制台，不碰会议主连接的摄像头 sender；第二连接的 offer 通过 `share_start` 发给信令服务，带 `transaction_id`。共享者从悬浮层选档（`applyShareTier`）：只写 `session.shareTier` 并让 `tuneShareSender` 重设共享 sender 的参数，不重开采集、不产生 SDP；这次没写成（读参数抛错、`setParameters` 同步抛错或异步拒绝）都回退档位与菜单选中项并 toast「切换到 <档位> 失败，已保留原画质」，共享继续；`encodings` 还没生成（`share_answer` 前）不算失败，档位先记下、answer 后的重试按它落参数；等待写入期间共享结束或换了一路时，迟到的拒绝不再动状态，避免把新共享刚复位的档位改回去。每路共享开始时 `session.shareTier` 复位为超清。共享连接有自己的超时计时器；`share_answer` 只在当前还有未完成的 `share_start` 事务且 `transaction_id` 相同时应用到共享 PC（已停掉或上一次尝试迟到的旧 answer 直接忽略），不提前清除计时器。计时器覆盖 offer/answer 之后直到共享连接的 ICE 状态或 `connectionState` 变成 `connected`/`completed` 才清除；answer 已回但连接停在 `new`/`checking`/`connecting` 等非失败状态时到点提示「共享连接超时」。`setRemoteDescription` 失败提示「共享连接协商失败」，服务端 lint/协商拒绝提示「共享连接参数不正确」等；这些超时与失败都只结束这一路并清理共享 PC、捕获轨与节点，不会调用主连接的协商或 `leaveMeeting`。已确认的共享绕过按钮重复发 `share_start` 被回 `SHARE_BUSY` 时，本地共享、共享 PC 与捕获轨继续，不执行清理；未确认的本地尝试也只有 `transaction_id` 相同的 `SHARE_BUSY` 才撤回，其他事务号的 `SHARE_BUSY` 只提示，不清本地状态。本地捕获视频轨 `ended`（浏览器停止条或关闭共享面）自动停止共享并发 `share_stop`；共享 PC 的 ICE 状态或 `connectionState` 变成 `failed` 或 `disconnected` 时停止并 toast「共享中断」（连接建立前后都按这一条处理，建立前另有上面的超时兜底）。

主连接的 `ontrack` 继续按 mid 索引流。Share Slot 的两个 mid 不在 `seatMids` 里，`bindRemoteTrack` 先识别 `kind === 'share'` 的那对 mid 并把流存进 `session.remoteStreams[mid]`：视频轨挂到共享画面节点的 video（只挂视频轨、节点自身 muted），共享声音挂到独立的隐藏 `<audio autoplay>` 元素；元素挂在会议屏下而不是共享窗格节点内，共享画面缩到底部条或网格时也不被移走。观看者不会把共享声音混进共享视频元素，因此共享声音与共享者的麦克风能同时听见。共享者自己的 share 行为空声明，主连接不会收到自己的 Share Source；本地预览用的是本地捕获流且静音，听不见自己的共享声音。

共享画面在 `share_resolved` 为 false、或远端还没拿到视频轨、或本地还没捕获到视频轨时显示占位提示「正在接入共享…」，隐藏 video；源就绪且有视频轨才显示画面。共享画面左下角只有一行低对比标签：自己的共享写「你的屏幕」，别人的写「<共享者 user_id>的屏幕」；可执行控件只在共享画面内的 `#share-overlay` 悬浮层里出现（见下）。所有观看者（含普通观看者）的悬浮层都有全屏按钮，共享者/Host 另有停止共享与录制共享。共享者的摄像头窗格（本地预览或远端 Tile）与参会者名单行都带「共享中」徽标；共享者自己那行也带。共享者自己关/开麦克风或摄像头、切换摄像头分辨率档位时只改会议上行，Share 捕获流、共享 PC、大窗画面与观看端共享远端视频音频都不受影响，主连接不重新协商。

共享画面的观看端缩放平移全在本地完成，实现在 `js/share-view.js`：`shareTile` 上存倍率（1~8 倍）与相对共享格中心的平移像素，直接写到共享 `<video>` 的 `transform: translate(x, y) scale(s)`，格子的 `overflow: hidden` 裁掉放大后溢出部分，悬浮层与标签不被缩放。鼠标双击在点击处步进 4 倍，再双击复位；滚轮先按 `deltaMode` 换算成像素（行模式每行 33px、页模式一屏高度，取不到视口高度时按 800px，像素模式原样），再以指针位置为锚在 1~8 倍连续缩放；放大后拖拽有界平移：边界按 `object-fit: contain` 后的实际画面尺寸与元素盒算（大窗已按画面比例收缩、画面恰好填满盒子；底条与网格的 16:9 格里非 16:9 内容留白更窄，当前倍率下内容溢出部分的一半），画面内容不会被完全拖出可视区；窗口尺寸、布局切换、网页全屏或真全屏变化后会重新钳制已有平移量。触屏双指捏合按两指距离比例缩放且中心跟随两指中点，单指拖动平移，双击 tap 与鼠标双击同义；真实触摸事件顺序（pointer 事件夹在 touch 事件前后、浏览器再合成 click/dblclick）下双 tap 只切换一次，不叠加合成 dblclick，单 tap 仍走窗格点击规则。步进与复位给 `video` 加 `.share-zoom-ease`（160ms transform 过渡），滚轮、捏合与拖拽去掉该类即时跟手；手势起点落在 `.share-overlay` 上的一律忽略。拖拽超过 5px 后通过共享格上的 `dataset.dragged` 吃掉紧随这次手势的窗格点击（被下一次点击消费，或在下一轮任务还没被消费就清掉），不吞之后独立点击，不改 Pinned（点击委托在 `meetingScreen` 上认这个标记）。缩放平移只在换共享者、共享结束或新共享开始时复位；共享画面节点是移动复用而非重建，所以布局切换、进出网页全屏与真全屏都保持当前倍率与平移；真全屏期间重排不搬动全屏共享节点，退出后再按当前视图重排。

共享停止路径有：底栏按钮（发 `share_stop` 与清理本地，成功后按钮恢复「共享屏幕」，无直接应答帧）、本地捕获轨 `ended`（自动发 `share_stop`）、共享连接建立前超时（发 `share_stop` 并 toast「共享连接超时」）、共享连接 ICE 失败或断开（发 `share_stop` 并 toast「共享中断」）、Host 的停共享中继（见下）、`share_start` 失败错误帧（清理本地尝试，服务端已回滚，不再发 `share_stop`）。清理包括关闭共享 PC、摘掉 ICE 与连接状态回调、停捕获轨、清计时器、移除共享画面与隐藏 audio、清共享状态与徽标；`resetSession`、`leaveMeeting` 与 `pagehide` 同样执行本地共享清理。一次还没拿到 `share_answer` 的开始被停掉后，它迟到的 `share_start` 错误帧按 `transaction_id` 忽略，避免在停止提示上再叠一条错误。共享者显式离开、套接字断开、被同 `user_id` Takeover 顶掉，或收到 `SERVER_RESTARTED` 后连接被关闭，都会经这些路径停掉本地捕获轨与共享 PC、清掉共享节点后回入会屏，不再往断开/失效的连接发共享帧。

Host 停别人共享的入口在共享画面悬浮层的「停止共享」按钮里，不在摄像头 Tile 的悬停轨上（`.tile-share-stop` 已删除）。悬浮层只在鼠标悬浮共享画面或键盘焦点进入时显示；本地是 Host 且当前共享者是别人时，点这个按钮发送 `host_share_stop {user_id, transaction_id}`（`user_id` 取当前共享者），不在本地改状态，等服务端与目标端流程；Host 自己正在共享时同一位置停的是自己的共享（发 `share_stop`），也可以用底栏按钮、浏览器停止条或关闭共享面停止。服务端也拒绝 Host 指向自己且自己正在共享的另一个 `host_share_stop`（`INVALID_ARGUMENT`），绕过页面发帧只得到会议用语 toast「共享请求无效，请重试」，不会中继或停止自己的共享。窄于 900px、侧栏收成抽屉并合上时共享画面悬浮层仍然可用；Host 的失败错误（`NOT_SHARING`、`NOT_HOST`、`INVALID_ARGUMENT` 等）用会议用语 toast（如「对方没有在共享」「只有 Host 可以停止别人的共享」），`NOT_HOST` 的 reason 含 `share` 时 `rejectText` 不会误写成「只有 Host 可以转让」。

目标端收到 `host_share_stop` 只在 `user_id` 恰好等于自己时才处理：缺 `user_id`、别人的或伪造的 `user_id` 直接忽略，自己没在共享时也安全忽略。自己正在共享时调用与底栏相同的 `stopShare`，发 `share_stop` 并 toast「主持人已停止你的共享」；清理会先摘掉捕获轨 `onended` 与共享 PC 的 ICE 回调再停轨、关 PC，因此停止后不会再叠出「共享中断」等第二条提示。目标发 `share_stop` 后服务端才清槽、重绑并广播 `seat_update`，所有页面的 Share 画面与徽标随之消失，槽位空闲后可以开始新的一路共享。Host 的 `host_mute` / `host_unmute` 只替换或恢复会议上行轨，不碰共享 PC、捕获轨与共享状态。

观看者的共享状态变化由 `seat_update` 驱动：共享者变化（无→有或换人）时清掉旧 Pin 并把 `session.pinned = 'share'`；同一共享者的后续快照不改变当前 Pin；共享结束（`share_user_id` 变空）清掉 `pinned`、移除共享节点、隐藏 audio 与徽标，并让视图回到网格或两人小窗。共享者离开时同一条快照也清掉其座位；若随后有新的共享者开始共享，仍能正常显示。共享结束或换人时只把共享 `video` 和隐藏 `audio` 的 `srcObject` 摘掉，Share Slot 那对 mid 的接收轨继续留在 `session.remoteStreams` 里：会议连接不会为同一条 transceiver 再发一次 `ontrack`，缓存删掉之后下一路共享挂不回去。上一路画面已经从节点上拿掉，不会继续显示。`stopShare` 在本地结束时也先清掉 `pinned`。共享期间 `publish_state`、开关麦/摄像头、切分辨率只改会议上行，共享捕获流与共享 PC 不受影响，主连接仍然不重新协商。

参会者面板 `#pane-people` 只放只读名单 `#people-list`，没有屏幕共享块。共享操作在共享画面节点内的悬浮层 `#share-overlay`（`.share-overlay`）：默认 `opacity: 0` 且 `pointer-events: none`，鼠标悬浮共享画面（大窗、网格或底部条）或键盘焦点进入时变为 `opacity: 1`、`pointer-events: auto`，移开消失；覆盖层及按钮不触发窗格 Pin。悬浮层外观与摄像头 Tile 的悬停轨 `.tile-rail` 复用同一组规则：底部居中的深色胶囊、`padding: 4px`、`gap: 6px`、`border-radius: 999px`，按钮是 28px 高的透明胶囊、图标+`.rail-text` 文字、悬停底色 `var(--btn-hover)`；`data-labels="off"` 或窗格窄于 260px 时与悬停轨一样藏文字只留图标。按钮的 `aria-label` 与 `title` 始终是完整动作。共享者/共享状态文字不重复放进悬浮层：左下角标签已写「你的屏幕」或「<共享者 user_id>的屏幕」，中央占位写「正在接入共享…」。共享者本人看到 `#share-overlay-stop`「停止共享」与 `#share-overlay-resolution`「分辨率」按钮打开的三档画质菜单「高清 / 超清 / 原画」（文案不带分辨率数字）：菜单复用底栏设备菜单的 `openMenu` 弹层（`#menu-pop` 平时挂在会议屏下，从共享格内按钮打开时临时搬进共享格——真全屏只渲染全屏元素及其后代，留在会议屏的菜单会被 top layer 盖住；菜单内的点击、滚轮与指针/触摸事件不冒泡到共享格的点击与缩放手势，关闭或退出真全屏时搬回会议屏并关闭；隐藏的 `#select-share-resolution` 持三项，菜单选中项经 `syncShareTierSelect` 永远跟着 `session.shareTier`；`openMenu`/`closeMenu` 记当前展开菜单的按钮，动态创建的菜单按钮与底栏三个一样复位 `aria-expanded`；共享节点拆除时，仅当当前菜单由该共享节点打开，`removeShareElements` 才 `closeMenu`，画质浮层不会留在原坐标；底栏菜单的打开按钮不在共享节点里，拆除不动它），Host 看别人的共享时同一位置看到「停止共享」（发 `host_share_stop`）和 `#share-overlay-record`；Host 看自己的共享时看到停自己的共享、录制与画质菜单；普通观看者的 `#share-overlay` 同样可见，但只显示 `#share-overlay-fullscreen` 全屏按钮，加上共享确实带声时的 `#share-overlay-mute`「静音共享 / 取消静音」，画质菜单与静音按钮一样不对非共享者显示。全屏按钮对共享者、Host 和普通观看者都出现，文字在「全屏」与「退出全屏」之间切换；常态点击弹两选项菜单「网页全屏 / 全屏」（复用 `openMenu` 弹层，隐藏的 `#select-share-fullscreen` 持两项，初始不选中任何一项、选后清空，菜单不标当前项；常态按钮带 `aria-haspopup="listbox"`），已在真全屏或网页全屏中时同一按钮直接退出（不再弹菜单，去掉 `aria-haspopup`）。选「全屏」请求浏览器真全屏，全屏对象是共享画面所在的格子 `.tile.share-tile`（悬浮按钮在全屏内仍可用）：标准 `requestFullscreen` 优先，缺失时依次回退 webkit/moz/ms 厂商前缀，`fullscreenEnabled` 为 false 或没有请求入口时视为不可用；请求同步抛错、被 Promise 拒绝，或无 Promise 的旧前缀/标准接口派发 `fullscreenerror`（及厂商前缀错误事件）也按不可用处理，自动退回网页全屏。真全屏期间窗口 resize、`seat_update` 或任何重排跳过全屏共享节点（移出或重新挂载全屏元素会退出全屏），布局类名、隐藏状态与按钮保持同步，退出后再按当前视图重排。按钮文案、`aria-label`/`title` 与 `aria-pressed` 由 `WebRoomShareView.isFullscreen() || session.shareZoom` 算出，并监听 `fullscreenchange` 及各厂商前缀事件重画；真全屏元素从标准与各前缀属性读取，退出选当前元素对应的厂商入口。真全屏请求与手势由 `js/share-view.js` 处理，网页全屏与侧栏恢复仍在 `client.js`。真全屏由浏览器原生 Esc 退出，现有页面 Esc 处理只认 `session.shareZoom`，两条路径不串；换共享者或共享结束会退出真全屏。网页全屏模式（`session.shareZoom = true`，`meeting-screen` 加 `.share-zoom`，也是真全屏被拒时的兜底）：共享画面独占大窗、`#strip` 隐藏，侧栏、右上角标签、顶栏 `.meeting-top` 与底栏 `.meeting-dock` 一起隐藏，`.meeting-stage` 去掉外围 padding、`.meeting-canvas` 去掉给悬浮底栏预留的 padding-bottom，画面铺满整个视口（会中提示 `#meeting-toast` 不在这批隐藏之列，仍浮在画面上）；不改写 `session.pinned`，退出后按原来的 Pin/网格和侧栏展开状态恢复。进入前若选中了聊天页则退回参会者，避免看不见的聊天吞掉未读；退出时恢复原页签。再次点击同一按钮、按 Esc 或共享结束/换人都会退出网页全屏（顶栏在网页全屏中不可见，顶栏视图切换不再能退出它）；网页全屏期间点击窗格不改变 Pin。共享者自己看到「停止共享」与录制控件；只有 Host 看到 `#share-overlay-record`，未录这路 Share 时写「录制共享」，录着时写「停止录制」；录着 Share 时共享画面左上角常显与摄像头录制同款的 `.tile-recording` 胶囊（`.recording-dot` 加「录制中」，`data-labels="off"` 时只留红点），它不放在悬浮层里，悬浮层只保留按钮。非 Host 页面的录制按钮内容、`aria-label`、`title` 都清空且 `hidden`，DOM 里没有录制中指示或「录制中」字样。Share Source 未就绪时录制的点击仍收到 `RECORDING_GATE` 并提示「共享尚未就绪，请稍后再试」。窄于 900px 时侧栏收成抽屉，但共享悬浮层仍在共享画面上可用，不依赖抽屉；共享者仍可用底栏按钮停止自己的共享。「共享中」徽标仍在共享者摄像头窗格与名单行。

静音共享声音是纯本端的开关：`session.shareAudioMuted` 翻转隐藏 `<audio data-share-audio>` 元素的 `muted`，不发任何帧；`syncShareMedia` 重挂声音流时按这个标志回放，共享结束或换共享者时复位为未静音（`shareAudioMutedFor` 记它属于哪一位共享者）。共享者本人没有这个按钮——本地预览从不播自己的捕获声。按钮是否出现取决于「这路共享带没带声音」，前端没有信令字段可读，判定用音频接收器真实收到的 RTP 包计数（`getTransceivers()` 里共享 audio mid 的接收器，`getStats()` 的 `inbound-rtp.packetsReceived`），共享期间每 2 秒比一次：还在涨就带声，停在旧值就没带。WebRTC 的两个现成信号都不够格：占位接收轨在 answer 一到就存在，「有轨」不代表「有包」；轨的 `muted` 状态在断流后翻回的时机没有保证，上一路共享留下的 unmute 会粘到下一路上——包计数不会说谎。接收轨自己的 `unmute` 事件只当「包到了，马上查一次」的提示，判定永远由轮询给出；上一路带声共享的最后一两只在途包最多让新共享的头一拍误亮一下，冻住后即熄。轮询只在有人共享时跑（共享出现即起、无共享者时停；直接换共享者时继续跑，新共享正需要它，`resetSession` 一并清理），读不到统计时维持上一次判定。

## 视图是本地 Pin

`renderLayout` 只搬已有的 `.tile`，不重建。`seatsReady` 之前，`#grid` 和 `#stage-view` 都藏着，只留「正在进入会议…」，避免后加入的人先看到自己的全屏。`www/webroom/js/client.js` 的 `renderLayout`

可见 Tile 的数量、是否有共享、`session.pinned` 以及共享网页全屏标志 `session.shareZoom` 交给 `WebRoomLayout.planView`，由它一次算出大窗、底条、是否网格、是否两人小窗、是否网页全屏、切换按钮是否显示和按下态；`renderLayout` 只执行算出来的结果。网页全屏只在有共享时生效，返回 `zoom: true`、`stage: 'share'`，不改写 `session.pinned`；`renderLayout` 据此隐藏底条并给 `#meeting-screen` 加 `.share-zoom`（样式再把顶栏、底栏、侧栏与预留间距一并隐藏），退出后按原 Pin 重新计算。`planView` 还负责清掉不在可见集合里的旧 Pin：没有共享时回到网格，共享期间则回到 Share 大窗。`www/webroom/js/layout.js` 的 `planView`

没有共享时可见 Tile 的数量决定视图。

- 1 个。清掉 `session.pinned`，永远是网格。`#view-seg` 隐藏，点击不切换。只藏名字条，静音徽标还在。
- 2 个，且还没有点过。对方在 `#stage`（按画面比例收缩居中），你在角上的 PiP。未拖过的小窗默认贴大窗画面的右下角，右、下各内缩 16px；画面盒子含这 16px 边距装不下小窗（宽或高任一不够）时退回舞台右下角，无中间态。每次重排都重算，摄像头关着或第一帧前先贴 16:9 占位盒（放得下就贴）；拖过一次后按舞台比例记的位置接管默认位。判定与锚点坐标由 `layout.js` 的 `pipAnchorFor` 纯函数给出，Node 单测把它与 CSS 停靠位的 16px 钉在一起。这个默认不写入 `session.pinned`。点击只交换谁大，不回到网格，`#view-seg` 隐藏。`nextPinForClick` 保留这套两人交换行为。
- 3 个及以上，且 `pinned` 为空。网格。列数由 `WebRoomLayout.gridFor` 按容器大小计算，宽高比是 `16/9`。`www/webroom/js/layout.js` 的 `gridFor`
- 3 个及以上，且有 Pin。被 Pin 的 Tile 独占 `#stage`（按画面比例收缩居中），其余进 `#strip`。

大窗里的 Tile 按画面自身的宽高比在可用区域里收缩、水平垂直居中，不裁、不拉，两侧空出来的地方是页面底色，不做模糊垫底。摄像头、共享、两人房角落小窗模式下的大窗都适用。画面尺寸未知时按 16:9 摆——第一帧还没到，或摄像头关着、窗格里只剩占位首字母——拿到真实尺寸后调整。网页全屏与真全屏不适用这条规则，共享仍铺满整个视口；小窗行、底栏、顶栏的位置和尺寸都不动。几何由 `layout.js` 的 `stageFitFor` 纯函数给出（Node 单测钉住），`renderLayout` 每次执行时量一次可用区域、现读一次画面固有尺寸（`<video>` 不 `hidden` 且 `videoWidth` 大于 0 才算已知），把结果写成 `.stage > .tile` 消费的两个自定义属性；画面的 `resize` 事件、`paintTile` 的显隐翻转都会触发重排，右上角侧栏标签与大窗顶边的对齐、共享平移的重钳都跟着同步生效。两人房角落小窗的默认位也以收缩后的画面盒子为锚：`renderLayout` 先量出画面盒子，再判小窗贴画面右下角还是退回舞台角，画面尺寸变化触发的重排让小窗跟着画面挪。`www/webroom/js/client.js` 的 `renderLayout`

共享期间 `visibleTiles()` 在本地预览后加入 `'share'`，共享结束移除；Share 的 `'share'` 身份不是 Member，`session.pinned = 'share'` 表示大窗显示 Share，没有 Pinned Member。

- 有 Share 且没有 Pinned Member：`planView` 把 `'share'` 放上 `#stage`，其他 Tile 进 `#strip`。共享开始、换成另一位共享者或结束走 `pinnedOnShareChange`：开始与换人清掉旧 Member Pin 并把大窗交给新 Share，同一共享者的后续快照不动当前 Pin，结束清掉 Pin 且不恢复共享开始前的 Pin。
- 有 Share 且某位 Member 被 Pin：大窗是这位 Member，Share 留在 `#strip`。点底部的人换大窗、点底部的 Share 格或点「演讲」回 Share 大窗；`演讲` 在共享期间把 `session.pinned` 置为 `'share'`，不会改去钉正在说话的人。共享声音挂在会议屏下的独立隐藏 `<audio>` 上，不随 Tile 搬动而摘下。
- 共享期间的单击规则由 `nextPinForClick` 给出：Share 已经在大窗时单击它保持 `'share'` 不变（不跳回网格，给双击放大留稳定画面），Share 在底条或网格时单击把它提回大窗；其余窗格保持原来的 Pin/取消 Pin 规则。底条里 Share 格与普通小窗同尺寸（200×112，上下边对齐），画面按比例缩放居中；`renderLayout` 判断底条是否滚动时统一用 `layout.js` 的 `STRIP_TILE_W`，CSS 里的像素宽度与高度由单测钉住。
- 有 Share 且点了「网格」：Share 与其他人一起进等大 `16:9` 网格，不跨列、不单独放大，格内画面用 `object-fit: contain` 按比例留白。点 Share 格或「演讲」回 Share 大窗。
- 有 Share 时即使可见格只有 2 个（包括只有自己且正在共享）：`planView` 不置 `pip`，走大窗 + 底条，`#view-seg` 保持可见可用；点 Tile 走普通 Pin 规则而不是两人交换，网格里点 Share 格能回到 Share 大窗。
- 共享结束：`planView` 在没有 Share 的 3 格及以上回到普通网格，在两人房回到原来的 PiP 并把 `#view-seg` 重新隐藏；共享期间被 Pin 的 Member 离开时，没有 Pinned Member 了，大窗回到 Share。

Pin 不发给服务器，离开房间也不保留。共享画面节点不是 `session.tiles` 的成员，`renderSeats` 的整房快照对齐不会把它当成消失的 Seat 删掉。

`#sidebar` 不是胶片条。它放参会名单和聊天。每次入会默认收起：宽屏与窄屏都只在视频窗格区右上角显示 `#btn-sidebar-open`「参会者 / 聊天」标签，其上边沿与当前可见窗格的顶边对齐（`positionSidebarHandle` 量实际窗格位置，网格垂直居中留白时也跟随），点击展开；展开后宽屏是停靠列（默认 320px，可在 280px 与 `min(600px, 45vw)` 之间拖，宽度记在 `localStorage` 的 `webroom-sidebar-width`），窄于 900px 是从右侧滑出的抽屉。展开态的 `#btn-sidebar-close` 在宽窄屏都显示，收起后焦点回到标签。收起时选中态退回参会者页（聊天看不见不算已读），未读红点同时画在收起标签 `#sidebar-handle-dot`、聊天页签和页面标题上；收起/展开状态不跨刷新记忆，离开会议和重新入会都回到默认收起。`meeting-screen.share-zoom` 时侧栏与标签都隐藏。底栏不放聊天/参会者按钮。两个页签 `#tab-people` / `#tab-chat` 直接切换面板。理由见 [ADR 0007](../../adr/0007-side-column-and-adaptive-grid.md) 和 [ADR 0009](../../adr/0009-sidebar-user-resizable.md)。名单是只读的，不能从名单上禁麦、转让或录制。Host 那一行永远在最前，其余人保持「自己，再按座位」的先后；名单行的徽标顺序是「主持徽标 → 共享中徽标 → 名字 → 你」，共享中与主持一样放在名字前。

## 已加入时长

顶栏右上角动作组最左是只显示不交互的胶囊 `#meeting-duration`（时钟图标加时间文本），顺序在视图切换 `.view-seg` 与「链接」`#btn-invite` 之前。时间从本地收到 `join_accept`（会议屏出现）起算，按整分钟向下取整，格式恒为 `hh:mm`，小时不封顶；离开后重新入会是全新会话，自然回到 `00:00`。走时由 `session.joinedAt` 锚点每秒从 `Date.now()` 重算，不做累加，后台标签页被节流也不漂移；`resetSession` 清掉间隔。它是数据不是标签：`data-labels="off"` 时不隐藏也不收窄，所以没有复用会把胶囊收成 36px 图标胶囊的 `.meeting-btn` 类。测试接缝是 `window.__webroomTestElapsed`。`www/webroom/js/client.js` 的 `renderElapsedDuration`

## 底栏关掉设备，Host 轨换成静音或黑帧

底栏是你自己把设备关掉。Host 轨是 [Host-muted](../../../GLOSSARY.md)。两套状态不要混。底栏顺序是麦克风、摄像头、共享屏幕、麦克风设备、摄像头设备、分辨率，不再有聊天或参会者按钮；每个底栏与顶栏按钮都有原生 `title` 悬浮提示，状态变化时更新文案。

底栏麦克风走 `setMicEnabled`，改 `audioTrack.enabled`。没有音频轨时按钮不可用。

底栏关摄像头会 `track.stop()`，把 `videoTrack` 置空，sender 仍握着那条已停止的轨。再打开时按当前档位重新 `getUserMedia`，然后 `replaceTrack`。摄像头按钮在承诺结束前是禁用的，避免连点。

入会时的采集顺序在 `captureLocalMedia`。`www/webroom/js/client.js` 的 `captureLocalMedia`

1. 音频加 720p 约束。成功则无提示。
2. 失败则只请求音频。提示「摄像头不可用，已关闭视频」。
3. 再失败则只请求视频。提示「麦克风不可用，已关闭麦克风」。
4. 仍失败则请求音频加无约束视频。提示「分辨率约束不被支持，已使用默认清晰度」。
5. 仍失败则没有流。提示「摄像头与麦克风都不可用，以只听模式入会」。
6. 浏览器没有 `getUserMedia` 时，提示「浏览器不支持媒体采集」。

上面凡是写出的提示都在窗格正上方，5 秒后消失。没有音频轨时藏起麦克风设备。入会时就没有视频轨，或列表里已经没有摄像头时，藏起摄像头设备。自己在会里关掉摄像头后，摄像头设备还留着。

档位只有 `480`、`720`、`1080`。升档前先停掉旧视频轨。交付画面的短边不到目标高度的 90% 算失败，并回滚。回滚成功时提示保留原分辨率；回滚再失败则关掉摄像头，提示写明摄像头已关闭。摄像头已经关着时，换档只记下 `session.tier`。

每次麦或摄像头变化，以及入会当时，`sendSelfState` 发两份相同的开关。DataChannel 帧是 `{ "kind": "state", "audio_muted", "video_muted" }`。WebSocket 帧是 `{ "method": "publish_state", "audio_muted", "video_muted" }`，且只在已经 `joined` 之后发。信令进程读不到 DataChannel，录制门闩读的是 WebSocket 这一份。`www/webroom/js/client.js` 的 `sendSelfState`

Host 的悬停轨对别人发送 `host_mute` 或 `host_unmute`。帧里 `audio` 和 `video` 都在，被点的那一路为 true，另一路为 false。`www/webroom/js/client.js` 的 `railMuteButton` 收到的帧若 `user_id` 不是你，直接忽略。`www/webroom/js/client.js` 的 `handleSignal` 的 `host_mute` 分支 这些帧只换会议上行（静音振荡器/黑画布），不影响共享捕获流、共享 PC 或推送的共享状态。

`applyHostMute` 把上行换成静音或黑帧，并关掉对应的底栏状态。音频是增益为 0 的振荡器。视频是 160×90 的画布，每 200ms 重画，`captureStream(5)`。别人发来的禁麦提示「Host 已禁止你的麦克风」或摄像头，和其余会中提示共用窗格正上方的一条，5 秒后消失，也可以点 × 提前关掉。关掉提示不会把设备打开。自己点底栏或自己窗格上的开关时不写这句，只写短句：关麦「已静音」，开麦「麦克风已打开」，关摄像头「摄像头关」，开摄像头「摄像头已打开」。

`applyHostUnmute` 只恢复当前关着的那一路。已经开着的不动。麦克风失败和摄像头失败各自吞掉，一路失败不取消另一路的成功提示。`www/webroom/js/client.js` 的 `applyHostUnmute`

你自己那条 Host 轨不发送 `host_mute`。它在本地调用 `applyHostMute`。Host-muted 期间切换设备，不得把真实麦克风或摄像头重新发出去。

`captureLocalMedia` 还没返回时若已收到 `host_mute`，`startMeeting` 在装上轨之后再执行一次 `publishHostMuteTracks`，避免入会把禁止冲掉。`www/webroom/js/client.js` 的 `publishHostMuteTracks`

## 聊天走这条 DataChannel

发送体是 `{ "kind": "chat", "text" }`，没有 `from`。空白丢掉。超过 `MAX_TEXT_LENGTH`（2000）不发送，并 toast。通道不是 `open` 时不发送。`www/webroom/js/chat.js:160`

服务器不把你自己的聊天回显给你。发送端用 `session.userID` 立刻在本地追加一条，CSS 类是 `self`。

收到的帧必须是 JSON，`kind` 为 `chat`，`text` 非空且不超过 2000，并且 `from` 非空。其余丢掉，也不亮未读点。正文按段写入，不用 `innerHTML`：`WebRoomChat.splitLinks`（纯函数，node 单测钉住切分规则）把文本切成文本段与 http/https 链接段，每段都经 `textContent` 建节点。切段只收 ASCII 可见字符，紧贴链接的中文与表情会终止它；链接段收尾时再剥掉句子标点（`.` `,` `;` `:` `!` `?` 和引号），括号只剥不配对的——`wiki/Foo_(bar)` 里配成对的右括号属于地址本身，「见 https://a.dev)」里那个才是句子的。剥完不剩字符就按光杆 scheme 处理，不算链接。链接段画成 `<a>`，点击不跳转——复制到剪贴板并 toast「链接已复制，请在浏览器打开」，把去不去、什么时候去留给用户。只有 http 与 https 被切段，`javascript:` 之类其他 scheme 一律按文本显示。自己发出去的消息走同一条渲染路径，链接同样可点。`www/webroom/js/client.js` 的 `receiveChat`

「超长即丢」是协议级约定，不是哪一端的实现偷懒：发送端与接收端都按 2000 字截住，超长的发送端 toast 且不发、接收端整帧丢弃不亮未读；服务端只校验 `text` 非空，然后原样转发，不加长度限制。两端一致的上限让超长消息在任何一端都到不了界面，也不会让不同端看到各截各的残文。

入会时若音频轨和视频轨都没有，`session.chatBlocked` 闩上。这样的 Member 仍能收消息，不能发。之后再关掉摄像头不会把这个闩补上。判断的是入会时有没有上行轨，不是现在是否静音。`www/webroom/js/client.js` 的 `startMeeting` 对 `chatBlocked` 的赋值

通道状态是第二重门：`session.chatChannelOpen` 随 `onopen` 置开、`onclose` 与 `onerror` 置关，没开时输入与发送禁用，composer 上方写「聊天通道尚未建立或已断开」。`join_accept` 一到就刷新这次可用性，不等取流结束。与上面的闩同时满足才可发送；两个原因都在时，无上行媒体的说明优先。发送瞬间的通道 toast 兜底保留，防的是可用性刷新与点击之间的空档。`www/webroom/js/client.js` 的 `applyChatAvailability`

Enter 发送，Shift+Enter 换行。`isComposing` 为真时 Enter 不发送。

未读点出现在侧栏聊天页签 `#chat-tab-dot` 上（底栏聊天按钮已移除，不再有 `#chat-dot`），标题前加 `●`。聊天页正开着、窗口也有焦点时，消息算已读。窄屏收起抽屉时会强制回到名单页，避免把藏着的聊天当成已读。

同一条通道上的 `kind: state` 不是聊天。`frameKind` 只返回 `chat`、`state` 或空。

## Host 录一路上行或 Share

只有 Host 能发 `record_start` 和 `record_stop`。目标是某个 `user_id` 的 Uplink，或通过共享画面悬浮层里的「录制共享」把目标换成当前 Share Source。已经有一路录制时，其他录制按钮禁用，点击不会改目标；在已有 Uplink 录制时点 `#share-overlay-record` 仍发 `record_start {share:true, transaction_id}`，服务端回 `RECORDING_BUSY`，toast「房间里已有一路录制」，原 Uplink 录制状态、窗格红点和 `tile-recording` 不变。非 Host 的轨保持 `hidden`。`www/webroom/js/client.js` 的 `sendRecordToggle`

`#share-overlay-record` 的点击分两种：`session.recordingShare` 为真时发 `record_stop {user_id: recordingUserID}`（带共享者 `user_id`，服务端按槽里的 `recordingShare` 选 `<共享者>.share`）；否则发带 `share: true` 的 `record_start` 和递增的 `share-record-<n>` `transaction_id`。`share_resolved` 为 false 时按钮仍可点但不会开始：服务端的 `RECORDING_GATE` 错误帧按 `transaction_id` 对应回本次录共享，toast 写「共享尚未就绪，请稍后再试」；Uplink 的 `RECORDING_GATE` 仍是「对方尚未就绪」。共享确认未就绪或录制槽是别人的目标时按钮文本恢复「录制共享」。Host 自己正在共享时共享画面标签是「你的屏幕」，也可以录自己的 Share。

录制进行中，只有 Host 的页面画录制标记：录 Uplink 时在被录成员的窗格左上角、录 Share 时在共享画面左上角显示红点和「录制中」，两者共用同一套 `.tile-recording` 胶囊，不贴到共享者摄像头 Tile 上，悬浮层不另放一份。录 Share 时所有 `.tile-record` 禁用且不显示成「停止录制」，转让按钮变灰但仍可点，离开按钮 toast「正在录制，请先停止再离开」并阻止发送 `leave`。被录的人和其他成员的页面不画任何录制标识，也不含 `recording_share`/`record_file`。顶栏「文字」关掉后，Host 的页面只留红点。录制按钮的悬停是「录制」。Host 在录制中点转让：按钮变灰但仍可点，提示「结束录制后才允许转主持」，不发 `transfer_host`。停录后按钮恢复。会中提示永远只有最新一条，浮在窗格正上方，不压缩画面。

自己的窗格左下角：麦关是黄胶囊「已静音」，摄像头关是同一格式的「摄像头关」，两个都关时并排，静音在前。别人的窗格不画这两枚。「文字」关掉后只留划掉的麦克风和划掉的摄像头。

停止之后，`seat_update.record_file` 进入 `showRecordTray`。托盘只在你是 Host、且 `recordingUserID` 已经空了的时候打开；默认收起的侧栏会同时展开，让 Host 直接看到预览和下载。文案是「{user_id} 的录像」；录 Share 时 `user_id` 是共享者。这个文件是该 Member 的上行或这一路 Share Source，不是混好的会议室画面。界面只写归属者，这句话留在文档里。共享结束或回滚连带停录时，服务端下发的那一帧直接带 `record_file`，Host 的 `recordingUserID`/`recordingShare` 清空，托盘出现下载链接；非 Host 的帧不带文件。`www/webroom/js/client.js` 的 `showRecordTray`

`safeRecordURL` 只接受以 `/record/` 开头的字符串。含有 `?`、`#`、`\`、`..`、`secret`、`file_path` 或 `downloadRoot` 的地址被丢掉，视频和下载链接都不会装上。下载文件名优先用 `file.name`。名字里有斜杠或 `secret` 时，下载名用 `uplink.mp4`。`www/webroom/js/client.js` 的 `safeRecordURL`

Host 正在录制时，离开按钮 toast「正在录制，请先停止再离开」，并且不发 `leave`。`pagehide` 同样不发 `leave`。套接字断开后信令停止这路录制，不交给下一位 Host，也不把预览交给下一位。服务器若回 `LEAVE_BLOCKED`，文案相同。

相关拒绝文案也在 `rejectText` 里。`NOT_HOST` 且原因含 `record` 时是「只有 Host 可以录制」。`RECORDING_BUSY` 是「房间里已有一路录制」。`RECORDING_GATE` 在 Uplink 是「对方尚未就绪」，带 `share-record-<n>` `transaction_id` 的录共享失败则 toast「共享尚未就绪，请稍后再试」。`RECORDING_DISABLED` 是「录制功能未开启」。`ZLM_ERROR` 是「视频服务出错，请稍后重试」。`SERVER_RESTARTED` 是「视频服务已重启，请重新入会」。`BAD_LAYOUT` 与 `BAD_DIRECTION` 是「连接参数不正确」。

## 页面边界

底栏有「共享屏幕」入口，名单行与窗格画「共享中」徽标；参会者面板只有只读名单，没有共享块。所有观看者在鼠标悬浮共享画面或焦点进入时都看到与摄像头悬停轨同款胶囊的 `#share-overlay`：共享者可停自己的共享，Host 可停别人的共享、并在 `#share-overlay-record` 里录制或停止录制当前 Share（包括自己的），普通观看者只看到 `#share-overlay-fullscreen` 全屏菜单按钮（网页全屏 / 全屏，已在全屏态时是退出全屏）；网页全屏把共享画面铺满整个页面视口并隐藏顶栏、底栏、侧栏与底部小窗。摄像头 Tile 悬停轨不再有停止共享入口。录制进行中离开和转让都仍被挡住。底栏和顶栏按钮都有悬浮提示；侧栏默认收起，由视频区右上角与窗格上边沿对齐的 `#btn-sidebar-open` 标签打开，宽窄屏都能再收起。Pin 和网格切换都不写入信令。会中套接字断开后不会保留会议 `RTCPeerConnection` 或共享 `RTCPeerConnection`。
