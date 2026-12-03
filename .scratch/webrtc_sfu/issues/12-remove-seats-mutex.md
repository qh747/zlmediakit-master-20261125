# 12 - 移除座位表互斥锁 `_seats_mtx`

Status: claimed

## 目标

`WebRtcSfuTransport` 的座位表 `_seats` 只在 transport poller 上读写。先把 `onShutdown` 的跨线程入口收敛到该线程，再删除 `_seats_mtx`。

## 改动

- `webrtc/WebRtcSfuTransport.cpp`：`onShutdown` 非本线程时改走 `safeShutdown`；删除五处 `lock_guard`
- `webrtc/WebRtcSfuTransport.h`：删除 `_seats_mtx` 与 `#include <mutex>`；注释改为「须在 transport poller 调用」
- `tests/integration/test_webrtc_sfu.py`：补 `close_stream` 与坏 offer 两条验收

## 验收

- 编译门禁：`cmake --build` 退出码 0，且 `release/linux/*/MediaServer` 存在
- `tests/integration/test_webrtc_sfu.py`（含新用例）与 `test_webrtc_sfu_dtls.py` 通过

## 明确不做

- `*Locked` 改名、`close()` 里 `_uplink_src` 时序、GOP 回放量、TSan、GLOSSARY/ADR

## 可选后续

- ThreadSanitizer 构建后重跑上述用例
