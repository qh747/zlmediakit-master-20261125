# 01 - PR 2 媒体面骨架（type=sfu）

Status: ready-for-agent

## 目标

`POST /index/api/webrtc?type=sfu` 能用一条 offer 拿到 answer，媒体面骨架落地。媒体流验证延至 02。

## 改动

- 新增 `webrtc/WebRtcSfuTransport.h/.cpp`：继承 `WebRtcTransportImp` + `MediaSourceEvent`；上行 `onRecvRtp` 写 `RtspMediaSource`；座位表 `SeatBinding`（seat_id + video/audio mid 对 + 源 + 双 RingReader）；`onDestory` 延迟注销仿 `WebRtcPusher`。
- 新增 `webrtc/WebRtcSfuPlugin.cpp`：`sfu_plugin` 工厂仿 `push_plugin`（含 kBroadcastMediaPublish 鉴权与断连续推认领）。
- 夹点：`webrtc/WebRtcTransport.cpp` `registerWebrtcPluginOnce` 注册 `("sfu", sfu_plugin)`。

## 验收

- 编译门禁：`cmake --build` 退出码 0 且 `release/linux/*/MediaServer` 存在。
- `tests/test_webrtc_sfu.cpp`：满员 offer 经 `RtcConfigure::createAnswer` 得到逐条镜像（m-line 数、direction 翻转、mid 一致、BUNDLE 含全部 mid）。
