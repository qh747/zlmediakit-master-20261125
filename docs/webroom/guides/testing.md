# 测试

C++ 单测不建 DTLS，盖不住真实媒体通路。那部分在 Python 集成脚本与 Go 测试里；这些用例没有 CI workflow，只能本地跑。

下面的命令都从仓库根目录出发，除非写了要先 `cd`。

## C++

`tests/test_webroom.cpp` 注册为 ctest 名 `test_webroom`。它构造一份 9 人满员 offer（含尾部 Share Slot 一对，共 20 条音视频 m-line，即 `2 * max_peers + 2`），检查 m-line 数量、音频和视频条数、`sendonly` 与 `recvonly` 的条数，以及 `createAnswer` 是否按 mid 镜像并翻转方向。

```sh
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j"$(nproc)"
ctest --test-dir build --output-on-failure -R '^test_webroom$'
```

没有编进 WebRTC 时，这个测试会被跳过。`ENABLE_WEBRTC` 默认 ON，`linux.yml` 的 `ctest` 会带上它。

## Go

在 `golang/signaling` 下：

```sh
go test -race -timeout 300s ./...
```

这覆盖配置、日志、媒体面 HTTP 客户端、房间、Layout、SDP lint（含共享 offer 的 `LintShare`），以及信令事务（含共享开始/停止、Host 停别人的共享只定向中继、非 Host / 目标没在共享 / 目标连接不在的拒绝、目标发 `share_stop` 才清槽广播、`host_mute` / `host_unmute` 不影响 Share、离开/断线删除会议与共享两条传输并清槽重绑空共享行、共享者离开后槽位可再次开始、Takeover 删两条传输清槽且可让其他成员重新共享、旧连接 deposed 后迟到的 leave/stop/start 不影响新连接与新共享、`Depose` 凭据清空包含共享传输、`RollbackJoin`/空房销毁的共享清理、`.share` 就绪翻转、发布准入、窄回滚与媒体面重启清房连同 Share 一起消失）。一房一路相关用例还钉住：第二名 Member 与共享者自己重复 `share_start` 都得到 `SHARE_BUSY`，无媒体面请求、不广播且原有共享与会议状态不变；未入会/未协商/离开后的 `share_start` 得到 `INVALID_ARGUMENT` 且不占槽、不调媒体面；占槽先于协商，协商中途 `on_room_join` 只放行占槽者的 `.share` 且后到开始直接 `SHARE_BUSY`；满员时共享者 `.share` 仍放行、其他 `.share` 与带点冒充都拒绝；lint/协商/answer 条数/bind 失败的窄回滚只删本次新建的共享传输并恢复空共享行，不碰会议传输与座位行；在飞开始与停止/接管/新开始交错时旧回滚不删新共享、不盖新绑定，整表已经写过时被接管顶掉的旧开始也会重绑空共享行并把快照送给新连接；离开卡在删除时另一 Member 立刻开始的新共享要等离开写完空共享行再落绑定，最后由新共享的整表覆盖。事务测试使用进程内的假媒体面（含只按住一次协商或 bind 的闸门），不需要 `MediaServer`。绑定表 JSON 断言与 Layout 测试钉住保留的 `share` 空声明行、有共享时非共享者的 `<共享者>.share` 行和 `2 * max_peers + 2` 条 m-line。

端到端测试在没有 `ZLM_webroom_BINARY` 时跳过。指到一个真实的 `MediaServer` 才会跑。

```sh
ZLM_webroom_BINARY="$PWD/release/linux/Release/MediaServer" \
  go test -v -timeout 900s -run 'TestE2E' ./test/e2e
```

这组检查直连代理开关、后加入者能看见已在的人、迟到的发布者把 `resolved` 翻成 true、超过 `MaxPeers` 的入会被拒绝，以及 `on_room_join` 拒绝未登记的流。

单个包可以收窄，例如 `go test ./internal/server -run TestJoin`。

## Node 纯函数

视图计算与聊天、语音、质量等纯函数在 `www/webroom/js/` 下，用 Node 内置的 `node:test` 直接跑，不需要浏览器或依赖：

```sh
for f in tests/js/*.test.js; do node "$f"; done
```

`tests/js/layout.test.js` 锁网格几何、Pin 点击和共享期间的视图结果：有 Share 且没有 Pinned Member 时大窗是 Share；有 Share 时只有两格也不收成两人小窗且切换按钮保持可见可用（含 solo + Share）；网格把 Share 算进等大 16:9 窗格、点 Share 格或「演讲」回 Share；共享开始、换人或结束清掉旧 Pin 且不恢复共享前的 Pin；没有共享的两人房仍保持角落小窗和隐藏的切换按钮。

## Python

集成脚本不是 pytest。解释器是 `python3`。依赖在 `tests/integration/requirements.txt`。

```sh
python3 tests/integration/test_webroom.py --server release/linux/Release/MediaServer
python3 tests/integration/test_webroom_dtls.py --server release/linux/Release/MediaServer
python3 tests/integration/test_config_body_limit.py
```

`test_webroom.py` 不建 DTLS。它的满员 offer 含尾部 Share Slot 一对（`2 * max_peers + 2` 条 m-line）；它检查 answer 镜像、bind 和 info 的声明语义、`resolved=false` 在发布前是成功、坏 offer 不会留下无法再入会的流，以及 `on_room_join` 拒绝时不创建 `MediaSource`。

`test_webroom_dtls.py` 需要 `aiortc` 和 `av`。它检查 DTLS 之后座位上的包在增加、绑定完成后 ≤2 秒客户端真的收到首个下行 RTP（服务端 info 的 packets 计数先于 flush 决策、分辨不了发送时延，断言锚在 aiortc 入站统计上）、`close_stream` 清空座位且进程还在、迟到发布者跨线程挂上、换源时出现一句 `reconcile source_switch`，`startRecord(hls)`→`stopRecord(hls)` 触发兄弟源注销后座位 `resolved` 保持 true 且包继续增长，以及上行 video 带 `a=rid`/`a=simulcast` 的 offer 在 negotiate 仍成功后于 DTLS 完成被拒绝（`webRoomInfo` 查不到该 transport、MediaServer 进程仍存活）。可选参数有 `--rtsp-direct-proxy`、`--dtls-timeout` 和 `--wait-seconds`。

`test_config_body_limit.py` 不启动服务器。它只读样本 `conf/config.ini`，确认 `maxReqSize` 是 `131072`，并且 `on_room_join`、`on_stream_changed`、`on_server_started` 存在且为空。

浏览器套件需要 Playwright 和 Chromium。

```sh
python3 -m playwright install --with-deps chromium
python3 tests/integration/test_web_frontend.py \
  --media-server release/linux/Release/MediaServer \
  --signaling release/linux/Release/signaling
```

它拉起真实的媒体面和信令服务，在 Chromium 里走进会议页。共享栈的 `max_peers` 是 2。另有 3 人 Share 流程、3 人 Host 停共享、3 人 Host 禁摄像头和 9 人满员的独立栈。`--headful` 可以看见窗口。

屏幕共享在浏览器套件里用 `page.add_init_script` 覆写 `navigator.mediaDevices.getDisplayMedia`，返回 canvas `captureStream()`（可加 `AudioContext` 音轨）来模拟选择器，并可切成取消（`NotAllowedError` / `AbortError`）、带声音请求被拒后纯视频降级，以及轨道 `ended`。单页用例钉住：`#btn-share` 在摄像头后、图标路径、文字开关关闭后的无障碍名、取消静默不弹提示不改状态、音频失败降级纯视频、共享中按钮变绿色停止方块与「停止共享」、本地预览静音不镜像按比例留白、隐藏共享声音元素在自己这边不出声、「共享中」徽标同时出现在窗格与名单、座位快照驱动的「正在接入共享…」占位/视图切换/结束清理、轨道 `ended` 结束共享、ICE 失败 toast「共享中断」与底栏按钮停止恢复、共享错误文案不落「入会失败：」前缀、观看者在 `share_user_id` 消失后清掉共享节点/隐藏音频/徽标与 Pinned 且下一位共享者不会继承旧视频或旧声音、共享者显式离开与媒体面重启都会停掉本地捕获轨并关闭共享 PC 回入会屏。参会者面板的「屏幕共享」块也由单页用例钉住：无 Share 时隐藏；有 Share 时在 `#pane-people` 内、`#people-list` 上方，自己的共享写「你的屏幕」、观看者写「<共享者>的屏幕」，`share_resolved` 由 false 翻 true 时状态从「正在接入共享…」变「正在共享」；观看者不显示停止按钮；切到聊天页时块随面板隐藏、切回参会者恢复；共享者键盘按 Enter 触发块里的「停止共享」后共享结束且块消失；800px 抽屉合上时可见的停止入口只有底栏按钮且仍能停掉自己的共享，展开抽屉时块不溢出、舞台大窗内没有新增控件。侧栏用例同时断言无 Share 时该块隐藏。共享事务错误按 `transaction_id` 区分，主连接 `__webroomNegotiationCount` 始终为 1。测试钩子 `__webroomTestSend` 走真实发帧路径注入共享帧：未入会/会议连接未协商时注入的共享错误只用会议用语 toast、留在会议屏且不拆主连接；未协商时真实 `share_start` 被服务端拒绝 `INVALID_ARGUMENT` 也不退会；把 `share_start.sdp` 改成坏 SDP 触发 `BAD_LAYOUT` 只结束本次尝试，摄像头/麦克风、主连接与协商计数不变，恢复后再开始仍能成功。

视图规则的单页断言还包括：共享出现自动占大窗、其他人缩到底部条；点底部成员后该成员上大窗且隐藏的共享 audio 元素仍是同一节点、仍连着音频流并继续播放；点底部 Share 格、网格里的 Share 格或「演讲」回 Share 大窗，有人正在说话时「演讲」也不去钉说话的人；网格里 Share 与成员格同宽同高、宽高比 16:9、画面 `object-fit: contain`；只有自己并且正在共享时「网格 / 演讲」可用，网格里点本地点上大窗、点 Share 格回 Share，停止共享后恢复单人网格；通过 `seat_update` 驱动共享开始/换共享者清旧 Pin、同一共享者快照（含成员开关麦或进出）保留正在看的人、被 Pin 的 Member 离开后大窗回 Share、共享结束清 Pin 并回到三人网格或两人 PiP（不恢复共享前的 Pin）；有共享的两人房不出现 `pip-float` 且切换按钮可见。

`share_case` 的独立栈（`max_peers=3`）拉三个真实浏览器：两人无共享时仍是 PiP（有一个 `pip-float`）且切换隐藏；开始共享后观看者大窗为 Share、标签「<共享者>的屏幕」、底部条保留摄像头格、隐藏 audio 元素存在且没有 `pip-float`、名单与窗格有「共享中」；点底部条成员上大窗、共享声音节点仍连接、同一共享者的新快照（后入会者加入）不抢回 Pin、「演讲」回 Share、网格里 Share 与其它格等大；后入会者沿入会连接直接看见进行中的 Share；第二位点击共享被拒并 toast「已经有人在共享」，再绕过按钮直接发真实 `share_start` 仍得到同样提示，自己的本地预览、摄像头/麦克风轨、主连接发送轨与会议画面都保持；共享者自己再注入一次 `share_start` 也收到 `SHARE_BUSY`，本地捕获、共享 PC、共享画面和「停止共享」按钮都继续；共享者停止后三人回网格、徽标与节点清理，剩两人时恢复 PiP 和隐藏的切换按钮。共享连接复用 `join_accept.ice_servers`，通过包装 `RTCPeerConnection` 记录并驱动 ICE 状态。

`share_host_stop_case` 的独立栈（`max_peers=3`，Host + 共享者 + 旁观者）拉三个真实浏览器：无共享时谁都没有「停止共享」入口；有人共享后只有 Host 在共享者的摄像头 Tile 悬停条上看到「停止共享」（与禁麦并排、停止方块图标），本地 Tile 和其他成员 Tile 不显示，非 Host 的轨与按钮不显示；窄窗口 800px、抽屉合上时入口仍在共享者 Tile 上可点；伪造/缺失 `user_id` 的中继和不在共享的人收到的帧被安全忽略；Host 禁共享者麦克风、摄像头再恢复（经真实 `host_mute` / `host_unmute` 帧）时 Share 保持、协商次数仍为 1；绕过页面用真实连接发 `host_share_stop`，非 Host 收到 `NOT_HOST` 提示「只有 Host 可以停止别人的共享」，Host 指向没在共享的人收到 `NOT_SHARING` 提示「对方没有在共享」；Host 点共享者 Tile 上的「停止共享」后共享者 toast「主持人已停止你的共享」（不叠其他提示），三人 Share 消失、槽位空闲，旁观者可以开始新共享且 Host 的入口跟到新共享者 Tile 上，之后用底栏正常停止。测试通过 `capture_signaling_ws` 记录页面连接发这两条原始协议帧，不改生产钩子。

`share_leave_takeover_case` 的独立栈（`max_peers=3`）拉真实浏览器验证离开与 Takeover：共享者直接关掉页面后，两个观看者的 Share 大窗/底部格/徽标/隐藏音频/Pinned 全部消失，回两人 PiP 且视图开关隐藏，剩下的 Member 能立刻开始新共享；同一 `user_id` 新页面接管后观看者丢失旧 Share，新页面正常开会但不在共享且从未调用 `getDisplayMedia`，旧页面被服务端断开后回入会屏并停掉本地捕获轨、关闭共享 PC、清掉共享节点，槽位随后仍可被其他人开始新共享。

error 帧的两种处置也在共享栈里钉住：协商完成前的 error 退回入会屏（offer 被换成过不了 lint 的 SDP，走真实的拒绝与重试链路；未入会的那一帧经页面测试钩子按服务端帧形状注入，同样退回入会屏）、协商完成后仍在会里维持 toast（Host 录只听成员收到 `RECORDING_GATE`）。收到 `join_accept` 之后的断线同样钉住：取流还挂着时关掉套接字，以及 `createOffer` 还挂着时关掉套接字，都回入会屏且状态行保持「与信令服务的连接已断开」，放行之后不被「协商失败」盖掉。取流还挂着时断线再入会，放行第一次取流不得改写新会话或发出 offer；这次再入会在取流结束前聊天入口已禁用。套接字已经打开、页面却收不到 `join_accept` 时同样钉住：入站帧被丢掉、套接字保持打开，约 10 秒后状态行是「连接信令服务超时，请确认服务已启动后重试」，加入按钮可再点，会议画面仍藏着。切档失败且回滚成功时，提示保留原分辨率；回滚再失败时，提示写明摄像头已关闭，摄像头关掉。

## CI

webroom 的这些用例不跑在任何 CI workflow 上：

- `go build` / `go vet` / `go test -race` / 带 `ZLM_webroom_BINARY` 的 `TestE2E`
- 上面的 Python 集成脚本（座位绑定 API、真实 DTLS、`maxReqSize` 上限）
- 浏览器套件（接缝与满员）

只有 C++ 单测 `test_webroom` 随 `linux.yml` 的 `ctest` 在 CI 里跑。改动 webroom
相关代码后，上面的命令必须在本地跑过。文档相对链接检查同样没有 CI，提交前本地
执行 `python3 tools/docs/check-links.py`。

## 覆盖不到的地方

- `test_webroom` 不断言 DataChannel、换源矫正或 DTLS。
- Go 的 `TestE2E` 把换源日志留给 `test_webroom_dtls.py`，自己不断言那一行。
- 浏览器套件的共享栈是 2 人。3 人 Share 流程单独起 `share_case` 栈，9 人只在 `full_room_case` 里看 offer 的 m-line 数量和字节数，不把 9 路画面都播完。
- 浏览器共享用例的屏幕内容来自 canvas 捕获与注入流，不验证真实系统选择器、系统声音权限或真实 ICE 连通后的远端共享画面；Host 停别人共享已有 `share_host_stop_case`，侧栏「屏幕共享」状态块在单页用例里，录制 Share 还没有浏览器用例。
- 没有一份提交进仓库的容量基准。人数、SDP 和队列的上限见 [排障与容量](operations.md)。
