# 媒体服务相对 `upstream/master` 的改动台账

基线：`upstream/master` @ `44c2b033`（与当前 `feature/develop` merge-base 相同）。
范围：`src/`、`server/`、`webrtc/`、`conf/config.ini`、媒体面测试与 CI。
不含：`golang/signaling/`、`www/webroom/`、`tests/js/`。

口径：每条记「文件 / 改了什么 / 为什么 / 来源」。细节见对应 ADR（本地票不进仓，台账不链 `.scratch`）。

## 现行条目

### 新增

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcRoomPeer.h` / `.cpp` | webroom 会议 transport：整表座位绑定、源解析、单 reader 分发（一个座位一个 ring reader，回调按包类型分到视频和音频；批末 flush 对整批计数；按 tuple+schema 认源，同名的其它协议那份注销不拆 reader；vhost 归一化与 `MediaSource` 构造同口径，只在关闭虚拟主机或 vhost 为空时折叠；DataChannel 先解析再判对象，非对象帧才丢弃；换源日志按调用方分开记，bind 打 `source_switch`、源重新注册打 `reconcile source_switch`、拆座位不打；onShutdown 幂等，三个入口只执行一次；DTLS 完成后先 onShutdown 再 CHECK 拒绝 simulcast answer；关流把 onShutdown 排到调用栈返回之后，muxer 才能清掉各协议源指针；扩展区在加密前的私有缓冲上清成填充） | 单 transport webroom 会议 | ADR-0001、ADR-0003、ADR-0011 |
| `tests/test_webroom.cpp` | 媒体面 webroom 单元测；满员 Layout 尾部预留 Share Slot 一对（先视频后音频），m-line 计数断言改为 `2 * max_peers + 2`，answer 仍逐条镜像 offer 且 BUNDLE 含全部 mid | 锁座位绑定与解析行为；满员协商覆盖 Share Slot 的两条 mid | ADR-0003、ADR-0005 |
| `tests/integration/test_webroom.py` 等 | webroom / DTLS / 前端 / body limit 集成测。录制标记只在 Host 页面出现；邀请链接打开后预填随机 userId。DTLS `close_stream` 等待媒体注册时让出事件循环，demux 下纯音频上行才能喂满 `wait_track_ready_ms` 并注册；DTLS 套件覆盖 simulcast offer 在握手后被拒绝且进程存活；浏览器套件覆盖 error 帧两处境处置（协商完成前一律回入会屏并重试，含未入会那一帧；协商完成后会中失败 toast）、麦克风切换失败停掉新取的流并弹兜底提示、{480,1080} 能力栈的初始档位（缺默认档时落兜底档 480）、聊天入口随数据通道状态门控（未开禁用、开即恢复、关后复禁）、聊天消息里的 http/https URL 渲染为可点链接（点击复制并 toast，javascript: 等其他 scheme 不切不点）、录制进行中 Host 的转让入口变灰仍可点，点击给出「结束录制后才允许转主持」且不发帧，停录后恢复（服务端 TRANSFER_BLOCKED 互斥的浏览器面）、每个栈开测前等过媒体面 on_server_started 钩子的启动重试（重试落在用例中途会清房断线，基线复现）、收到 join_accept 之后断线（含取流尚未结束）回入会屏且断线原因不被随后的协商拒绝盖掉；取流挂起期间断线再入会，旧取流兑现不得改写新会话或发出 offer，且第二次取流还挂着时聊天入口已禁用；套接字打开后若 10 秒内没有 join_accept，入会表单写「连接信令服务超时」且加入按钮可再点（入站帧被丢掉、套接字保持打开）；切档失败且回滚成功时提示保留原分辨率，回滚再失败时提示摄像头已关闭且摄像头关掉；满员 Layout 尾部预留 Share Slot 一对，满员 offer/answer、九人满员 m-line 计数（含 data channel 时为 `2 * max_peers + 3`）断言随之更新；浏览器套件新增屏幕共享用例（底栏按钮与无障碍名、取消静默与纯视频降级、本地预览/隐藏共享声音/轨 ended、共享占位与视图规则、ICE 断开提示与停止恢复、2/3 人真实共享与后入会者可见）；浏览器套件覆盖顶栏「已加入时长」胶囊（视图切换移到复制链接左侧、时长位于右上角动作组最左、恒为 `hh:mm` 且小时不封顶、真实间隔走时、不随文字开关收起、重新入会归零）；浏览器套件覆盖其他事务号的 `SHARE_BUSY` 只提示、不清仍在等待应答的本端共享开始；浏览器套件还覆盖共享画质三档（高清/超清/原画、默认超清、原画显式清分辨率封顶、切档失败回退与停后重开复位）、观看端共享缩放平移（双击 4 倍/复位、滚轮 1~8 倍并先按 `deltaMode` 归一（行模式每行 33px、页模式一屏高度）、触屏捏合与单指拖动、按 `object-fit: contain` 实际画面算有界平移并在布局/窗口尺寸/全屏变化后重钳、真实触摸事件顺序下双 tap 只生效一次、拖拽只吞紧随点击）、底条 Share 格与普通小窗同尺寸（宽高一致、画面按 contain 等比缩放）、全屏菜单与真全屏请求共享格（悬浮层「全屏」按钮弹「网页全屏 / 全屏」两选项菜单：网页全屏铺满整个页面视口并隐藏顶栏、底栏、侧栏与底部小窗，Esc 或同一按钮退出，选「全屏」请求共享格、标准与厂商前缀回退、Promise 拒绝与 `fullscreenerror` 都退回网页全屏、没有 Fullscreen API 时也退回网页全屏、全屏中 resize/座位快照/重排不搬动全屏节点、真全屏中从共享格内打开的画质菜单临时挂入共享格且退出全屏时关闭搬回会议屏）；浏览器套件覆盖大窗按画面自身比例收缩居中（远端竖屏 canvas 流钉住后量大窗盒子宽高比等于画面的 videoWidth / videoHeight、水平垂直居中、右上角侧栏标签跟着大窗顶边、窗口 resize 后仍成立；网页全屏仍铺满整个视口、真全屏请求仍落在共享格上；竖屏共享的平移边界按收缩后的新几何断言，底条与窗口尺寸变化后的重钳不变）；浏览器套件覆盖竖屏画面在网格、底部小窗行与本地预览里完整显示（canvas 流造 720×1280 画面挂到真实下行座位，量到 `object-fit: contain` 且留边为窗格自己的底色，同一窗格搬进底条后规则不变，横屏窗格仍是 `cover`）；浏览器套件覆盖两人房角落小窗默认位贴大窗画面右下角（16:9 对方画面下小窗右、下缘距画面各 16px 且完全落在画面上，竖屏画面装不下时退回舞台右下角且两种停靠态不叠加，真实鼠标拖动后重排按记忆位置恢复） | 闸门与浏览器套件；锁住屏幕共享的起停、视图、占位、声音与错误提示；demux 套件不再被阻塞轮询卡死；锁住上行多层 rid 拒收；锁住协商完成前任何 error 都自动回入会屏（未入会那一路不再只写状态行留下灰按钮）；锁住切换失败时新取的设备被停掉不泄漏；锁住缺默认档时初始档位落 480；锁住通道未开时聊天入口不再只靠发送瞬间的 toast 兜底；锁住 URL 点击复制到剪贴板、其余 scheme 仍是纯文本；锁住录制态把转让入口变灰可点、点击只本地拒绝，停录后恢复；锁住参会者名单把 Host 放在第一行、其余人先后不变；锁住只听入会的提示在窗格上方、两路设备按钮都藏起；启动重试落在空房间表，用例不再被启动竞态打断；锁住收到 join_accept 之后断线回入会屏，且断线原因不被随后的协商拒绝盖掉；锁住取流挂起期间断线再入会不会被旧取流改写；锁住打开后干等 join_accept 也会在 10 秒后超时，加入按钮可再点；锁住切档回滚成功时保留「已保留原分辨率」，回滚失败时摄像头关掉并写明已关闭；锁住满员协商在加长后的 Layout 上仍逐条镜像 offer 且 BUNDLE 含每个 mid；锁住屏幕共享起停与视图规则；锁住收起标签悬浮时底色保持不透明、不再透出底下的画面；锁住其他事务号的 `SHARE_BUSY` 只提示，不拆掉仍在等待应答的本端共享开始；锁住共享画质档位参数、观看端全屏菜单与网页全屏/真全屏生命周期与缩放平移边界（含触屏真实事件顺序）；锁住大窗里的画面不被裁切、不拉伸，网页全屏与真全屏的铺满与请求对象不变；锁住竖屏画面在窗格里不再被裁成中间一条、横屏画面照旧填满；锁住未拖过的两人房角落小窗默认跟着大窗画面走、画面放不下时退回舞台角且拖动记忆压过默认位 | ADR-0001、ADR-0005、ADR-0015、ADR-0016 |
| `tests/integration/requirements.txt` | 集成测依赖 | 同上 | — |

### 修改（基线文件上的叠加）

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcTransport.cpp` / `.h` | 注册 `room`→`room_plugin`；`_ssrc_to_track_send` 在 protected；BYE 与上游一致 | 入会专用鉴权；子类 mid 查找；回基线 BYE | ADR-0001、ADR-0010 |
| `server/WebApi.h` / `.cpp` | `type=room` 回 token；`/webRoomBinding`（`CHECK_SECRET`）、`/webRoomInfo`（`id` + per-transport token，不认 secret）；`apiDebug` 正文上限 128KiB 只定义在 `WebApi.h`，超出只记总字节数 | 入会可删、座位声明；info 面向持 token 的成员自查与测试；满员会议室 SDP 不再在 4KB 处被截断，上限不会在两处各写一份 | ADR-0010、ADR-0003 |
| `server/WebHook.cpp`、`src/Common/config.h` / `.cpp`、`server/pyinvoker.*` | `kBroadcastRoomJoinAuth` / `on_room_join`；`python_api_debug` 使用 `WebApi.h` 里的同一上限 | 入会闸门；Python 调试日志与 C++ 一样能放下整份 SDP | ADR-0010 |
| `conf/config.ini` | `maxReqSize=131072`；`on_room_join` 留空；`datachannel_echo` 段与基线一致 | 满员 offer；入会鉴权默认关闭 | ADR-0010 |
| `tests/CMakeLists.txt` | 挂入 `test_webroom` | 编译 webroom 单测 | ADR-0003 |

### 不属于 webroom 会议主线、单独成节

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `.github/workflows/docker.yml` / `docker_py.yml` | `on:` 收窄为 `workflow_dispatch` 等 | 避免 fork 误推官方 Docker Hub | AGENTS.md |
| `package/build_linux_arm64.sh` | 删掉构建收尾的 `find \| head -50` | `pipefail` 下 `head` 读满后退出，`find` 收到 SIGPIPE，编译和 ctest 已通过也会把 Linux_ARM64 判失败 | CI |

## 维护规则

1. 改 `upstream/master` 已有文件或新增媒体面文件时，同一次提交追加本台账。
2. 条目只写结论、理由与来源，不写代码细节。
3. 回退时删掉对应现行条目，不留历史记录。
4. 硬决策仍写 ADR，台账链过去。
