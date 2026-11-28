# 03 - 座位源解析改为按 tuple 查全局表（删除自建注册表）

Status: resolved

## 目标

座位在 `[rtsp] directProxy=0`（解复用/转协议）下也能正确挂载，并在成员断线重连后自动恢复。

## 问题

`WebRtcSfuTransport` 自建的 `s_room_src` 表登记的是 transport 自己的 `_uplink_src`
（`RtspMediaSourceImp`）。`directProxy=0` 时该对象的 ring 永不创建、永不进全局表，
真正承载媒体的是 muxer 内另一颗 `RtspMediaSource`。于是查表得到无 ring 的空壳，
补挂监听按对象地址比对永不命中。详见 `docs/adr/0003-sfu-seat-source-resolution.md`。

## 改动

- `webrtc/WebRtcSfuTransport.h`：`SeatBinding` 增加声明的 `stream`，`source` 改为
  `std::weak_ptr`；`onRoomSourceRegistered` 换成 `onRoomSourceChanged(tuple, regist)`，
  新增 `reconcileSeatLocked`。
- `webrtc/WebRtcSfuTransport.cpp`：删除 `s_room_src` 与 `registerRoomSource` /
  `unregisterRoomSource` / `findRoomSource`；新增 `resolveSeatSource`，按
  `(vhost, app, stream)` 查全局表（vhost 取房间自己的，不再硬编码 `DEFAULT_VHOST`）；
  `bindSeats` 去掉取源失败的 `CHECK`，差量比较只看声明；回显拆成 `bound` / `resolved`
  并回显 `stream`；`kBroadcastMediaChanged` 监听改为按 tuple 对账，回调只拷 tuple 与
  事件类型（注销事件在 `~MediaSource` 里发出，不能取 `shared_from_this()`）。
- `tests/integration/test_webrtc_sfu_dtls.py`：新增 `--rtsp-direct-proxy` 开关；
  收窄 `wait_track_ready_ms`（解复用模式下源要等 muxer 内所有 track 就绪才注册，
  默认 10s 会把 late-publisher 场景拖到超时边界）。
- `tests/integration/test_webrtc_sfu.py`：断言 `bound` / `resolved` 正交（未推流时
  `bound=true` 且 `resolved=false`）及 `stream` 回显。
- 文档：`GLOSSARY.md` 新增 Seat Declaration / Seat Resolution；新建 ADR 0003；
  `docs/webrtc_sfu/design.md` §6.4、§7.3、§7.4 同步。

## 验收

- 编译门禁：`cmake --build` 退出码 0 且 `release/linux/*/MediaServer` 存在。
- `test_webrtc_sfu.py` 全绿（SDP 镜像、座位生命周期、hook 鉴权、bound/resolved）。
- `test_webrtc_sfu_dtls.py` 在 `--rtsp-direct-proxy 1` 与 `0` 下各连跑三次全绿。
- 回归证据：仅回退 `webrtc/WebRtcSfuTransport.*`、保留新用例，`--rtsp-direct-proxy 0`
  下 late-publisher 场景稳定失败（`bound seat never produced downlink packets`）。

## 不做

- 不动 `totalReaderCount()` / `close()` / `getLossRate()`：`RtspMediaSourceImp` 已把
  muxer 内观众汇总进 `totalReaderCount()`，三个回调没有解复用相关缺陷。
- 不改 `push_plugin` 与 `RtspMediaSourceImp` 的 `directProxy` 分支。
- 不改 Go 信令侧。

## Comments

解复用模式下 late-publisher 场景的等待时间由 `MediaSink` 的 track 就绪超时决定：
bob 只推音频，SDP 声明的 video m-line 永无帧，`checkTrackIfReady` 要等满
`wait_track_ready_ms` 才 `emitAllTrackReady`，源这才注册。这是既有行为，与座位解析
无关；测试把这一个场景的超时收到 2s，避免用例卡在边界上。
