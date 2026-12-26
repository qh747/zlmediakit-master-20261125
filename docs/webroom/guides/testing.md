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

这覆盖配置、日志、媒体面 HTTP 客户端、房间、Layout、SDP lint（含共享 offer 的 `LintShare`），以及信令事务（含共享开始/停止、Host 停别人的共享只定向中继、非 Host / 目标没在共享 / 目标连接不在的拒绝、目标发 `share_stop` 才清槽广播、`host_mute` / `host_unmute` 不影响 Share、离开/断线删除会议与共享两条传输并清槽重绑空共享行、共享者离开后槽位可再次开始、Takeover 删两条传输清槽且可让其他成员重新共享、旧连接 deposed 后迟到的 leave/stop/start 不影响新连接与新共享、`DeposeWithShare` 凭据清空包含共享传输、`RollbackJoin`/空房销毁的共享清理、`.share` 就绪翻转、发布准入、窄回滚与媒体面重启清房连同 Share 一起消失）。一房一路相关用例还钉住：入会 offer 协商期间共享被开始时，放行后的整表绑定用锁内最新状态重算并带上新的 `alice.share` 行，共享期间共享被停止时旧计划里的 `.share` 行不会写回；接管清掉活动共享时不等新连接 offer 就立即重绑剩余成员的空共享行并向他们广播，普通共享者被接管时在线 Host 当场收到 `record_file`（新连接只发 join、发坏 offer 或随后正常 offer 都不重复广播或预览），Host 自身被接管时预览保留到新连接 offer 成功后的初始表；Host 指向自己且自己正在共享的 `host_share_stop` 得到 `INVALID_ARGUMENT` 且不中继；第二名 Member 与共享者自己重复 `share_start` 都得到 `SHARE_BUSY`，无媒体面请求、不广播且原有共享与会议状态不变；未入会/未协商/离开后的 `share_start` 得到 `INVALID_ARGUMENT` 且不占槽、不调媒体面；占槽先于协商，协商中途 `on_room_join` 只放行占槽者的 `.share` 且后到开始直接 `SHARE_BUSY`；满员时共享者 `.share` 仍放行、其他 `.share` 与带点冒充都拒绝；lint/协商/answer 条数/bind 失败的窄回滚只删本次新建的共享传输并恢复空共享行，不碰会议传输与座位行；在飞开始与停止/接管/新开始交错时旧回滚不删新共享、不盖新绑定，整表已经写过时被接管顶掉的旧开始也会重绑空共享行并把快照送给新连接；离开卡在删除时另一 Member 立刻开始的新共享要等离开写完空共享行再落绑定，最后由新共享的整表覆盖。录制 Share 也由 Go 事务测试钉住：`record_start {share:true}` 指向当前共享者、流名 `<共享者>.share`、不检查共享者麦/摄像头/Seat、无共享/未就绪/非 Host 的拒绝、任何占用下的 `RECORDING_BUSY`、Host 录自己和共享者 Tile 不误标、`recording_share` 与 `record_file` 只进 Host 帧、共享者自停/Host 停对方后目标停/显式离开/断线/Takeover 自动停录并交预览、Host 离开不交下一位、共享录制中离开与转让拦截、起录飞行中共享结束的复核停录，以及普通 Uplink 录制回归。事务测试使用进程内的假媒体面（含只按住一次协商或 bind 的闸门），不需要 `MediaServer`。绑定表 JSON 断言与 Layout 测试钉住保留的 `share` 空声明行、有共享时非共享者的 `<共享者>.share` 行和 `2 * max_peers + 2` 条 m-line。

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

`tests/js/share-view.test.js` 锁共享画面观看端的纯函数：16:9 画面铺满格子、竖屏与更宽画面按 contain 留白、画面尺寸未知时按格子盒计算、1 倍不能平移、4 倍铺满画面的平移上限是溢出的一半、竖屏画面按实际宽度钳制、倍率夹在 1 到 8、滚轮 `deltaMode` 归一（行模式每行 33px、页模式按视口高度并在无高度时兜底 800px、像素模式原样）、全屏请求优先标准接口再走 webkit 前缀、退出跟当前全屏元素所属的那组接口走。

`tests/js/layout.test.js` 锁网格几何、Pin 点击和共享期间的视图结果：有 Share 且没有 Pinned Member 时大窗是 Share；有 Share 时只有两格也不收成两人小窗且切换按钮保持可见可用（含 solo + Share）；网格把 Share 算进等大 16:9 窗格、点 Share 格或「演讲」回 Share；共享开始、换人或结束清掉旧 Pin 且不恢复共享前的 Pin；没有共享的两人房仍保持角落小窗和隐藏的切换按钮；网页全屏（`planView` 第四参数 `shareZoom`）在有共享时把 Share 放上大窗并隐藏底条、保留原 `pinned`，无共享标志不生效，退出后按原 Pin 恢复。共享期间的单击规则：Share 已在大窗时单击保持 `'share'` 不跳网格，Share 在底条或网格时单击把它提回 `'share'` 大窗，其余窗格点击规则不变；并钉住底条 Share 格与普通小窗同尺寸（200×112，`layout.js` 的 `STRIP_TILE_W` 与 CSS 规则一致、没有单独的 Share 尺寸覆写）。布局单测还直接读 `style.css` 钉住共享格四组全屏前缀规则（标准、webkit、moz、ms）各自独立成条、不混写在同一选择器列表里；锁大窗收缩几何 `stageFitFor`（16:9 画面在 1256×438 的可用区域里收缩成 778×438、竖屏 246×438、16:10 700×438、画面尺寸未知回 16:9、可用区域未量出给合法零值、区域与画面等比时原样填满、盒子不超出区域且比例偏差不超过 1px）；锁两人房角落小窗的默认位 `pipAnchorFor`（16:9 画面盒 778×438 贴画面、竖屏 246×438 退回舞台角、恰好 332×201 贴、331×201 与 332×200 退回、画面盒或舞台未量出退回），并把 CSS 小窗规则里的 right/bottom 16px 与 `layout.js` 的内缩常量钉在一起；并钉住 `.stage > .tile` 消费渲染层写的两个尺寸自定义属性（`--webroom-stage-w` / `--webroom-stage-h`），名字写岔会让大窗静默退回撑满——单测只读 CSS、钉消费这一边，client.js 写属性的那一侧由浏览器用例 `test_stage_tile_shrinks_to_the_picture_and_survives_resize` 端到端盖住；并钉住竖屏 Tile 的朝向规则（Tile 带竖屏标记时 `<video>` 的 `object-fit` 是 `contain`，不带标记的窗格保持 `cover`）——单测同样只钉 CSS 这一份，client.js 打标记的那一侧由浏览器用例 `test_portrait_picture_shows_whole_in_grid_and_strip` 端到端盖住。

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

它拉起真实的媒体面和信令服务，在 Chromium 里走进会议页。共享栈的 `max_peers` 是 2。另有 3 人 Share 流程、3 人 Host 停共享、3 人 Host 录 Share（开启 MP4）、3 人 Host 禁摄像头和 9 人满员的独立栈。`--headful` 可以看见窗口。

屏幕共享在浏览器套件里用 `page.add_init_script` 覆写 `navigator.mediaDevices.getDisplayMedia`，返回 canvas `captureStream()`（可加 `AudioContext` 音轨）来模拟选择器，并可切成取消（`NotAllowedError` / `AbortError`）、带声音请求被拒后纯视频降级，以及轨道 `ended`。录 Share 用例给 canvas 定时重绘（`animate=True`），这样真实媒体面能收到帧并真的注册 Share Source / 写出 MP4 文件；静态 canvas 不会产生帧，`share_resolved` 会一直停在 false。单页用例钉住：`#btn-share` 在摄像头后、图标路径、文字开关关闭后的无障碍名、取消静默不弹提示不改状态、音频失败降级纯视频、共享中按钮变绿色停止方块（16×16 圆角方块 `stopDock`）与「停止共享」、本地预览静音不镜像按比例留白、隐藏共享声音元素在自己这边不出声、「共享中」徽标同时出现在窗格与名单、座位快照驱动的「正在接入共享…」占位/视图切换/结束清理、轨道 `ended` 结束共享、ICE 失败 toast「共享中断」与底栏按钮停止恢复、共享错误文案不落「入会失败：」前缀、观看者在 `share_user_id` 消失后清掉共享节点/隐藏音频/徽标与 Pinned，下一位共享者源就绪后仍能挂上 Share Slot 缓存里的接收轨、共享者显式离开与媒体面重启都会停掉本地捕获轨并关闭共享 PC 回入会屏。另有一条两人真实媒体用例：双方入会并看到对方摄像头后开始共享，观看端不注入共享轨，断言共享窗 `videoWidth` 与 `videoHeight` 都大于 0。假显示器记录 `getDisplayMedia` 的约束与 `applyConstraints` 调用，并可模拟采集尺寸大于档位上限（canvas 仍是 320×180，但 `getSettings()` 报 3840×2088）：单页用例断言请求视频只含 `frameRate: {ideal: 15, max: 15}`、不请求宽高（带声音失败后的纯视频降级请求沿用同一约束），不再记录「采集超出 1080p」告警，共享轨 `contentHint='detail'`、`applyConstraints({frameRate:{min:5,max:15}})` 被调用，并通过包装 `RTCPeerConnection` 断言默认超清档共享 sender 的 `degradationPreference='maintain-resolution'`、`maxBitrate=2500000`、`maxFramerate=15`、绝对上限 `scaleResolutionDownTo={maxWidth:1920,maxHeight:1080}` 和面向旧浏览器的 `scaleResolutionDownBy≈2` 回退（按实际采集尺寸 3840×2088 等比缩到 ≤1920×1080）。参会者面板只断言 `#pane-people` 只有 `#people-list`、页面不存在 `#share-panel`。共享画面悬浮层也由单页用例钉住：共享画面内存在 `#share-overlay`，默认 `opacity: 0` 且不接指针，鼠标悬浮或键盘焦点进入后 `opacity` 变 1 且可点击，点覆盖层不触发窗格 Pin；悬浮层容器与按钮复用摄像头悬停轨的计算样式（底部居中、`border-radius: 999px`、深色胶囊、28px 透明胶囊按钮），文字开关关闭或共享窗格窄于 260px 时 `.rail-text` 与悬停轨一样隐藏，关掉文字后静音/画质按钮的 padding 与停止/全屏一样收成 `0 8px`，键盘焦点落到这四颗（含停止/录制/全屏）时都有 2px 强调色 outline，停止按钮带 `aria-label/title` 与 14px 悬停轨图标，底栏停止共享按钮的图标是 16×16、12×12 内方块的描边圆角方块；共享者/ Host 自己看到「停止共享」与「录制共享」，Host 看别人的共享时看到「停止共享」与「录制共享」，普通观看者的悬浮层可见且只显示「全屏/退出全屏」放大按钮；网页全屏用例（`test_share_page_fullscreen_toggle_layout_and_exit` 先移除 Fullscreen API，从菜单选「网页全屏」）验证同一按钮切换进入/退出（文案与 `aria-pressed` 同步）、网页全屏时共享占满整个视口并隐藏顶栏、底栏、侧栏/右上角标签与底条（窗格区 padding 清零）、保留原 Pin 且退出后恢复、常态按钮带 `aria-haspopup="listbox"` 退出态去掉，支持 Esc、换共享者与共享结束自动退出、网页全屏期间点窗格不改 Pin，且隐藏展开的聊天页时不会吞未读、退出后恢复展开状态与聊天页签；`test_share_fullscreen_menu_offers_page_and_browser` 钉住两选项菜单「网页全屏 / 全屏」：两项都不标当前项、网页全屏铺满视口并隐藏顶栏底栏、Esc 退出、选「全屏」请求落在共享格子上且真全屏中再点同一按钮直接退出不弹菜单、没有 Fullscreen API 时「全屏」退回网页全屏（顶栏底栏隐藏、共享格铺满视口）；新增 `test_share_fullscreen_requests_tile_and_falls_back_when_refused` 注入假 Fullscreen API 与事件，断言菜单两选项、选「全屏」请求落在共享格子上、按钮文案/aria/`aria-pressed` 跟随真全屏进出、标准与 webkit 前缀回退、`fullscreenEnabled=false` / 拒绝 / 能力缺失时退回铺满视口的网页全屏（顶栏底栏隐藏）、原生退出事件只复位按钮不误入网页全屏；新增 `test_share_zoom_pan_persists_across_layout_and_resets` 用真实鼠标断言大窗单击 Share 不改 Pinned、双击在点击处 4 倍（计算样式 transform 为 `matrix(4, 0, 0, 4, ...)`）与再双击复位、滚轮以指针为中心在 1~8 倍连续缩放并夹紧、行模式滚轮（`deltaMode=1`，每格 3 行）按每行 33px 归一成一格约 99px 的缩放量、悬浮层上的滚轮与双击被忽略、拖拽有界平移并吃掉随后点击不改 Pinned、底条 Share 格与普通小窗同尺寸、缩放平移跨底条/网页全屏/真全屏保持、换共享者/共享结束/新共享开始复位；新增 `test_share_touch_pinch_drag_and_double_tap` 用合成两指 TouchEvent 断言捏合按距离比例缩放且中点跟随、单指拖动平移、拖拽后点击被吃掉、双击 tap 复位与点击处放大 4 倍、悬浮层上的触摸手势被忽略；不重复显示「你的屏幕」或「正在共享」文字；Host 录制这路 Share 时共享画面左上角常显红点「录制中」胶囊（悬浮层里不再重复、文字关闭后只留红点）且按钮变「停止录制」；共享者键盘按 Enter 触发悬浮层「停止共享」后共享结束且节点消失。静音共享声音由三个用例钉住：单页用例先断开真实信令（`__webroomTestDisconnect`，防止本端摄像头注册触发的真实 `seat_update` 冲掉注入的共享者）再注入共享者与持续增长的包计数（`__webroomTestShareAudioStats` 缝；真实 `getStats` 读数经 `getTransceivers` 的 mid 定位共享 audio mid 的接收器），断言按钮只在带声判定为真时出现、点击只翻本端 `[data-share-audio]` 的 `muted` 与文案且不重协商、共享结束或换共享者后静音复位、共享者自己没有这个按钮；真实媒体用例拉两个浏览器，带声共享（oscillator 真出包；无头环境里 AudioContext 有时带着 suspended 起动，用例给共享页包一层构造即 resume 的 wrapper 让音频稳定出包）后观看者看到按钮并可本端静音，停掉后紧跟纯视频共享，音频接收器的包数冻在旧值（最后几只在途包最多顶一拍），按钮必须消失并保持消失——这正是轨 `muted` 信号会粘滞、包计数能修掉的衔接场景。800px 抽屉合上时悬浮层仍可在共享画面上悬停操作，右上角与窗格上边沿对齐的 `#btn-sidebar-open` 标签打开抽屉、打开后隐藏、收起后焦点回到标签；单页侧栏用例断言入会后宽屏默认收起、只显示右上角标签、标签上边沿与实际可见窗格的顶边齐平（网格垂直居中时也随窗格顶边）、展开/收起会改变窗格区宽度并把焦点还给标签，未读红点同时画在聊天页签、收起标签与标题上，收起时聊天页签退回「参会者」，以及名单行徽标顺序为「主持 → 共享中 → 名字 → 你」，悬浮收起标签时底色保持不透明深色（标签浮在视频画面上，半透明底色会让底下的画面透出）；底栏断言不再有 `#btn-people` / `#btn-chat`，只保留六个按钮；顶栏与底栏全部按钮的 `title` 文案以及麦克风/摄像头/文字开关的状态文案由独立用例断言；顶栏右上角动作组最左的「已加入时长」胶囊（位于视图切换与复制链接之前、恒为 `hh:mm` 且小时不封顶、真实的 1 秒间隔自己走到下一分钟、不随文字开关收起、离开后重新入会归零）也由独立用例断言。侧栏用例同时断言无 Share 时没有共享块或悬浮层。共享事务错误按 `transaction_id` 区分，主连接 `__webroomNegotiationCount` 始终为 1。共享连接超时用例用 init script 包装 `RTCPeerConnection`，让第二条共享连接在 `share_answer` 应用后仍停在 `checking`/`connecting`：10 秒后只结束这一路并提示「共享连接超时」，会议、摄像头与协商计数不变，可再次发起共享。共享中自己关/开麦克风的用例用两个页面验证共享 PC、捕获流、大窗和观看端共享远端视频/声音保持，主连接不重协商。切换分辨率档位的用例用共享者加只听观看者（避免假摄像头被第二个页面占用）验证切到 1080/480 只改摄像头轨，共享捕获流、共享 PC、观看端共享远端视频/声音和摄像头设备选择都不变。共享画质菜单由单页用例钉住：共享者悬浮层出现「分辨率」按钮打开的三档菜单「高清 / 超清 / 原画」（文案不带分辨率数字，复用 `openMenu` 弹层，当前档标 `.on`，默认超清），选高清把共享 sender 的 `scaleResolutionDownTo` 与码率改成 1280×720 / 1.2Mbps，选原画把旧的 `scaleResolutionDownTo` 显式清掉、等比回退倍数改为 1、码率上限改成 6Mbps，采集流、共享 PC 与主连接都不动；把 sender 的 `setParameters` 换成拒绝后选原画，提示「切换到 原画 失败，已保留原画质」、档位与参数回退、共享继续；停止后重新共享档位复位超清；菜单开着时捕获轨 `ended` 会拆掉共享节点并关掉 `#menu-pop`。`test_share_quality_menu_inside_real_fullscreen` 钉住真全屏期间从共享格内按钮打开的画质菜单临时挂进共享格（`#menu-pop` 在共享格内），菜单里的滚轮不触发缩放也不退出全屏，选「原画」生效后关闭并搬回会议屏，浏览器原生 Esc 退出真全屏时菜单关闭且搬回会议屏。无共享时打开底栏分辨率菜单后喂 `seat_update` 重排，菜单仍开着；共享进行中打开底栏菜单后共享结束，底栏菜单仍开着。观看者在静音用例里断言没有画质菜单入口。测试钩子 `__webroomTestSend` 走真实发帧路径注入共享帧：未入会/会议连接未协商时注入的共享错误只用会议用语 toast、留在会议屏且不拆主连接；未协商时真实 `share_start` 被服务端拒绝 `INVALID_ARGUMENT` 也不退会；把 `share_start.sdp` 改成坏 SDP 触发 `BAD_LAYOUT` 只结束本次尝试，摄像头/麦克风、主连接与协商计数不变，恢复后再开始仍能成功。另有 `SHARE_BUSY` 事务归属用例：拦截第一次 `share_start` 让本端保持待应答，再经 `__webroomTestSignal` 注入其他 `transaction_id` 的 `SHARE_BUSY`，断言只 toast「已经有人在共享」，本地捕获轨、共享 PC、共享画面与待应答事务都保留，主连接不重协商。修复回归还钉住：无 Promise 前缀接口异步派发 `webkitfullscreenerror` 与标准 `fullscreenerror` 都退回网页全屏；真全屏期间 resize、`seat_update` 与切 Pin 重排不移动或重新挂载共享节点、不派发退出（假 Fullscreen API 在节点被移出或重新挂载时退出全屏），退出后按当前 Pin 恢复视图；平移边界按 `object-fit: contain` 后的实际画面尺寸算，竖屏画面在大窗拖到边角被钳到实际边界，缩进 200×112 底条和缩小窗口后旧平移量被重新钳制且 transform 与状态一致；真实触摸顺序（PointerEvent + TouchEvent + 兼容 click/dblclick）下双 tap 只放大 4 倍一次并复位，不被合成 dblclick 抵消，单 tap 仍走窗格点击规则；触屏拖动不合成 click 时只在下一轮任务内吞掉紧随点击，之后的独立单 tap 仍能提起底条 Share 格。

视图规则的单页断言还包括：共享出现自动占大窗、其他人缩到底部条；大窗上单击 Share 保持 Pinned 为 `share` 不跳网格；点底部成员后该成员上大窗且隐藏的共享 audio 元素仍是同一节点、仍连着音频流并继续播放；点底部 Share 格、网格里的 Share 格或「演讲」回 Share 大窗，有人正在说话时「演讲」也不去钉说话的人；网格里 Share 与成员格同宽同高、宽高比 16:9、画面 `object-fit: contain`；底条里 Share 格宽 200px、与普通小窗同宽；只有自己并且正在共享时「网格 / 演讲」可用，网格里点本地点上大窗、点 Share 格回 Share，停止共享后恢复单人网格；通过 `seat_update` 驱动共享开始/换共享者清旧 Pin、同一共享者快照（含成员开关麦或进出）保留正在看的人、被 Pin 的 Member 离开后大窗回 Share、共享结束清 Pin 并回到三人网格或两人 PiP（不恢复共享前的 Pin）；有共享的两人房不出现 `pip-float` 且切换按钮可见。大窗按画面比例收缩由两条单页用例钉住：远端座位挂上 canvas 流造的 720×1280 竖屏画面后钉住，量大窗盒子宽高比等于该画面的 `videoWidth / videoHeight`（1px 内）、水平垂直居中、右上角侧栏标签顶边跟着大窗顶边，窗口 resize 到 960×600 后仍成立，再钉本地预览（假摄像头 1280×720）回到 16:9 盒子；共享大窗先收缩成 778×438，进网页全屏仍铺满整个视口、退出后收缩恢复，真全屏请求仍落在共享格上、退出后收缩同样恢复。两人房角落小窗的默认位由 `test_pip_corner_anchors_to_the_picture` 钉住：16:9 对方画面（canvas 流）下小窗右、下缘距画面各 16px（±1px）且完全落在画面上，第一帧之前先贴 16:9 占位盒；换成竖屏 720×1280 画面后退回舞台右下角、身上没有内联定位（两种停靠态不叠加）；真实鼠标拖动小窗后喂同一份座位快照触发重排，小窗按记忆停在拖过的位置、不再用默认位。竖屏共享的平移边界用例按收缩后的几何量：大窗盒子就是竖屏比例，contain 后画面填满盒子，4 倍横向边界约 ±366px 一次拖拽可达；16:9 画面收缩成 778×438 后一次拖拽走不到新边界，只断言平移真实移动且停在新边界内，随后缩进底条与缩小窗口的重钳断言不变。单页用例用 canvas 流造 720×1280 的竖屏画面（远端 Tile 走 `__webroomTestRemoteStream` 挂到真实下行座位上，伪造第三格凑够三窗格），断言第一帧之前窗格保持 `cover`、网格里 `object-fit` 变为 `contain` 且留边是窗格自己的底色、同一窗格点伪造格上大窗搬进底条后规则不变、横屏的本地预览（假摄像头 1280×720）始终 `cover`。

`share_case` 的独立栈（`max_peers=3`）拉三个真实浏览器：两人无共享时仍是 PiP（有一个 `pip-float`）且切换隐藏；开始共享后观看者大窗为 Share、标签「<共享者>的屏幕」、底部条保留摄像头格、隐藏 audio 元素存在且没有 `pip-float`、名单与窗格有「共享中」；点底部条成员上大窗、共享声音节点仍连接、同一共享者的新快照（后入会者加入）不抢回 Pin、「演讲」回 Share、网格里 Share 与其它格等大；后入会者沿入会连接直接看见进行中的 Share；第二位点击共享被拒并 toast「已经有人在共享」，再绕过按钮直接发真实 `share_start` 仍得到同样提示，自己的本地预览、摄像头/麦克风轨、主连接发送轨与会议画面都保持；共享者自己再注入一次 `share_start` 也收到 `SHARE_BUSY`，本地捕获、共享 PC、共享画面和「停止共享」按钮都继续；共享者停止后三人回网格、徽标与节点清理，剩两人时恢复 PiP 和隐藏的切换按钮。共享连接复用 `join_accept.ice_servers`，通过包装 `RTCPeerConnection` 记录并驱动 ICE 状态。

`share_host_stop_case` 的独立栈（`max_peers=3`，Host + 共享者 + 旁观者）拉三个真实浏览器：无共享时谁都没有共享悬浮层；有人共享后 Host 在共享画面悬浮层看到「停止共享」与「录制共享」（默认隐藏、悬浮后显示），共享者自己看到「停止共享」但录制按钮隐藏且清空，普通观看者的悬浮层可见但只显示放大按钮；摄像头 Tile 悬停轨不再有 `.tile-share-stop`；窄窗口 800px、抽屉合上时悬浮层仍可在共享画面上悬停看到并点停止；伪造/缺失 `user_id` 的中继和不在共享的人收到的帧被安全忽略；Host 禁共享者麦克风、摄像头再恢复（经真实 `host_mute` / `host_unmute` 帧）时 Share 保持、协商次数仍为 1；绕过页面用真实连接发 `host_share_stop`，非 Host 收到 `NOT_HOST` 提示「只有 Host 可以停止别人的共享」，Host 指向没在共享的人收到 `NOT_SHARING` 提示「对方没有在共享」；Host 悬浮共享画面点「停止共享」后共享者 toast「主持人已停止你的共享」（不叠其他提示），三人 Share 消失、槽位空闲，旁观者可以开始新共享且 Host 的共享悬浮层跟到新共享者（仍可停），之后用底栏正常停止。测试通过 `capture_signaling_ws` 记录页面连接发这两条原始协议帧，不改生产钩子。

`share_leave_takeover_case` 的独立栈（`max_peers=3`）拉真实浏览器验证离开与 Takeover：共享者直接关掉页面后，两个观看者的 Share 大窗/底部格/徽标/隐藏音频/Pinned 全部消失，回两人 PiP 且视图开关隐藏，剩下的 Member 能立刻开始新共享；同一 `user_id` 新页面接管后观看者丢失旧 Share，新页面正常开会但不在共享且从未调用 `getDisplayMedia`，旧页面被服务端断开后回入会屏并停掉本地捕获轨、关闭共享 PC、清掉共享节点，槽位随后仍可被其他人开始新共享。

`host_record_share_case` 的独立栈（`max_peers=3`，`enable_mp4=True`，录制落盘与 `downloadRoot` 都指向本栈临时目录）拉 Host、共享者、旁观者三个真实浏览器：无共享时三边都没有共享悬浮层；共享后 Host 悬停共享画面看到「录制共享」，非 Host（含共享者）的录制按钮 `hidden` 且内容清空、DOM 里没有 `录制中` 或托盘；用 hook 把 `sharer.share` 的 `share_resolved` 翻 false 后悬停点录制得到「共享尚未就绪，请稍后再试」且不开始录制；翻回 true 后悬停点录制走真实 `startRecord` 与 MP4，悬浮层里按钮变「停止录制」，共享画面左上角出现常显的红点「录制中」胶囊且悬浮层不重复，共享者摄像头 Tile 不出现录制标记，窗格录制按钮禁用、转让变灰且点击提示「结束录制后才允许转主持」、离开提示「正在录制，请先停止再离开」；Host 悬停点停止后托盘给出 `/record/` 下载链接且 GET 200。随后用 `tile-record` 真的录共享者 Uplink 并验证红点，再悬停点「录制共享」得到服务端 `RECORDING_BUSY` 提示「房间里已有一路录制」且原 Uplink 录制与红点保持。之后依次验证共享者自停、Host 在共享画面悬浮层点「停止共享」让目标 `share_stop`、共享者页面断开、Host 播放并录自己的 Share 后自停：每次 Share 结束，录制自动停、Host 托盘出现新的可下载 `/record/` 文件，非 Host 无录制状态与托盘。录制路径用真实媒体面，但 Share 画面仍来自定时重绘的 canvas 假显示；测试 Room id 不含媒体面密钥字面量 `e2e`，避免媒体面客户端把返回路径里的密钥脱敏后导致下载找不到文件。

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
- 浏览器共享用例的屏幕内容来自 canvas 捕获；多数观看端断言仍注入共享轨，不验证真实系统选择器、系统声音权限。`test_share_viewer_sees_real_share_picture` 不注入观看端共享轨，只断言真实媒体面上的共享窗出画。`host_record_share_case` 用定时重绘的 canvas 让真实媒体面注册 Share Source 并写出 MP4、走真实 `/record/` 预览下载，但画面仍是假显示，不验证真实屏幕内容。Host 停别人共享已有 `share_host_stop_case`，共享画面悬浮层与 Host 录制控件在单页用例和 `host_record_share_case` 里。
- 没有一份提交进仓库的容量基准。人数、SDP 和队列的上限见 [排障与容量](operations.md)。
