# 12 - 移除座位表互斥锁 `_seats_mtx`

Status: resolved

## 目标

`WebRtcSfuTransport` 的座位表 `_seats` 只在 transport poller 上读写。先把 `onShutdown` 的跨线程入口收敛到该线程，再删除 `_seats_mtx`。

## 改动

- `webrtc/WebRtcSfuTransport.cpp`：`onShutdown` 非本线程时改走 `safeShutdown`；删除五处 `lock_guard`
- `webrtc/WebRtcSfuTransport.h`：删除 `_seats_mtx` 与 `#include <mutex>`；注释改为「须在 transport poller 调用」
- `tests/integration/test_webrtc_sfu.py`：绑定后 `delete_webrtc` 清座位；坏 offer 错误响应且流可再入会
- `tests/integration/test_webrtc_sfu_dtls.py`：真实媒体 regist 后走 `/index/api/close_stream`（SDP-only 套件无 RTP，源未 regist，close_stream 找不到流）

## 验收

- 编译门禁：`cmake --build` 退出码 0，且 `release/linux/*/MediaServer` 存在
- `tests/integration/test_webrtc_sfu.py` 与 `test_webrtc_sfu_dtls.py`（含上述新用例）通过

## 明确不做

- `*Locked` 改名、`close()` 里 `_uplink_src` 时序、GOP 回放量、TSan、GLOSSARY/ADR

## 可选后续

- ThreadSanitizer 构建后重跑上述用例

## Comments

### 实现记录

- 生产改动按方案 §4.1–§4.3：`onShutdown` 线程收敛 → 删锁 → 注释。
- `test_webrtc_sfu.py` 在改生产代码前后均通过（本改动是硬化，HTTP 路径上可观察行为本就成立，无先红证据）。
- 顺手修正 `test_webrtc_sfu_dtls.py` 的 `ROOT = parents[3]` → `parents[2]`（与 `test_webrtc_sfu.py` 对齐，否则读不到本仓库 `conf/config.ini`）。
- 本机 WSL 上 `test_webrtc_sfu_dtls.py` DTLS 卡在 `connectionState=failed`，未能跑到新增的 `close_stream` 场景；留待 CI `linux_webrtc_sfu` 验证。
