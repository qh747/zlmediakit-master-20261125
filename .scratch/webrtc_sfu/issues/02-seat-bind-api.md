# 02 - PR 3 座位绑定接口（webrtc_sfu_bind / webrtc_sfu_info）

Status: ready-for-agent

## 目标

座位绑定/换绑/解绑可用，媒体流在同一条 transport 的对应 mid 上流转，换座不重新协商。

## 改动

- `webrtc/WebRtcSfuTransport.cpp`：`bindSeats`（整表声明、差量应用、Seat 原子换绑、显式 `track`+`bind_mid` 传参、`[seat=N] source_switch` 日志）、`getSeatInfoList`。
- `server/WebApi.cpp`：`POST /index/api/webrtc_sfu_bind`、`POST /index/api/webrtc_sfu_info`（无 CHECK_SECRET）；夹点：`type=sfu` 的 `/index/api/webrtc` 响应附加 `token`。

## 验收

- `tests/integration/test_webrtc_sfu.py`（临时配置 maxReqSize=131072）：满员 offer 不断连、SSRC 互不冲突、token 可用（DELETE delete_webrtc 200、POST 被拒）、绑定回显一致、换绑一次 `[seat=N] source_switch`、重放无扰动、非法 mid 报错不改座位、解绑空置。
- 编译门禁同 01。
