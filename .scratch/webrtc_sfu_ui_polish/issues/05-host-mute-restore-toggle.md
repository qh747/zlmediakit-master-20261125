# 05: Host 禁用↔恢复 toggle（含自禁用与新信令 host_unmute）

**Status:** done

**What to build:** Host 的窗格悬停轨从单向「禁麦/禁摄」变成双向 toggle：目标处于关着状态时显示「恢复麦/恢复摄」，点击发新信令 `host_unmute`，对端自动重新打开并推流；Host 自己的窗格也获得同样的禁用/恢复按钮（语义＝本端开关，与底栏静音/关摄同一状态，不加自指 host_mute）。

对使用者可见的效果：Host 悬停任意窗格（含自己）都能看到当前媒体状态对应的动作；禁了某人后再看是「恢复」，点了就真的恢复。

**根因（现状核实）：** `host_mute` 是一次性单播，服务端不存状态，协议里**不存在** Host 侧解除路径（现由被禁者自己点底栏解除）；本地窗格轨只有「录制」按钮；轨按钮文案构造时写死，无 toggle 态；Go 端 host_mute 明确拒绝自指。

**已拍板的语义：** 「恢复」判据＝目标当前处于关着状态（不区分是谁关的——Host 对座位媒体双向控制）；恢复后对端自动重新打开推流；自禁用＝本端开关。

- [x] `internal/protocol/protocol.go`：`MethodHostUnmute="host_unmute"` + 出站 `HostUnmute{UserID,Audio,Video}`（镜像 HostMute；入站复用 MuteAudio/MuteVideo 字段）
- [x] 新 `internal/sfu/host_unmute_tx.go` `handleHostUnmute`：镜像 handleHostMute 的校验（已入会/至少一标志/房间在/发送者是 Host/目标是另一在线成员）后向目标单播；signaling.go 分发表加 case
- [x] 新 `host_unmute_test.go`：镜像 host_mute_test.go 用例。TDD 行为红（对现状可编译，2 FAIL：方法未知、relay 永不到达）→ 绿，`go test ./...` 全包通过
- [x] 前端目标侧：`case 'host_unmute'` → `applyHostUnmute`：`audio&&!micOn` 走 `setMicEnabled(true)`（自动路由 restoreHostMutedMic）；`video&&!camOn` 走 `setCamEnabled(true)`（重取流、清 hostMutedVideo）；提示与禁止提示共用同一条横幅（showHostRestoreTip），文案「Host 已恢复你的…」；开着时无操作
- [x] 前端 Host 侧：轨按钮文案随状态翻（远端读 `session.mutedUsers/videoMuted`，本地读 `session.micOn/camOn`，共用 setMediaRailLabel）：关着→「恢复麦/恢复摄」，开着→「禁麦/禁摄」；点击时现读状态决定发 host_unmute 还是 host_mute
- [x] `syncRailLabels()` 挂在 receiveState（远端状态唯一入口，WS publish_state 是上报而非回声，不经此）；本地轨经 renderLocalTile 整体重建天然不陈旧
- [x] 第 ⑤ 项：`renderLocalTile` 轨在录制前加「禁麦/禁摄」，Host 门闩与录制同一道（syncRecordingChrome）；点击＝`setMicEnabled(!micOn)`/`setCamEnabled(!camOn)`，即与底栏同状态同路径，不加自指 host_mute
- [x] GLOSSARY.md 新增 **禁止** 词条（Host 远程关他 Member 的麦/摄；被禁者可自行再开；Host 可 host_unmute 取消）——「禁用」（控件不可用）与「关掉」（自己关）都不是它

**验收：** 双浏览器：A（Host）悬停 B 窗格点「禁麦」→B 麦关、A 侧栏同步、再悬停显示「恢复麦」→点→B 自动重开；A 对自己窗格点「禁摄」→自己画面关、再点「恢复摄」→回来；非 Host 看不到这些按钮；B 自己也能随时再开（原「可自行再打开」不回归）。

## Comments

- code-review（标准轴）：两处判断题已修——① 禁麦/禁摄两闭包形状重复，参数化为 railMuteButton(kind)（与本地轨 selfMediaButton 同一手法）；② 状态帧先于座位快照到达时新建窗格的档位文案错档（点击动作本就现读状态故不受影响），renderSeats 末尾补一次 syncRailLabels() 关掉这个窗口。
