# Docs: webrtc_sfu

`docs/webrtc_sfu/` 是 SFU 会议的长期文档。本文件规定什么改动必须更新哪些文档。

## 触发范围

- `webrtc/**`
- `golang/webrtc_sfu/**`
- `www/webrtc_sfu/**`
- `server/WebApi.cpp` / `server/WebApi.h` 的 SFU 端点
- `conf/config.ini` 的 SFU hook、`maxReqSize`
- `tests/**` 的 SFU 测试
- `.github/workflows/linux_webrtc_sfu.yml`
- 以及任何会改变上述文档所述行为的改动

## 改动类型 → 必更文档

| 改动 | 文档 |
| --- | --- |
| WebSocket 方法、错误码、Layout、seat_update | `reference/signaling-protocol.md` |
| ZLM HTTP 接口、`on_sfu_join`、`on_stream_changed`、`on_server_started` | `reference/media-plane-api.md` |
| 编译、配置项、部署拓扑、启动 | `guides/deployment.md` |
| 用户可见行为、边界、非目标 | `overview/features.md` |
| 组件、时序、并发、生命周期 | `overview/architecture.md` |
| C++ 媒体面内部结构 | `internals/media-plane.md` |
| Go 信令服务内部结构 | `internals/signaling-service.md` |
| 前端渲染、媒体控制、聊天 | `internals/frontend.md` |
| 测试、CI、本地运行 | `guides/testing.md` |
| 日志、排障、容量、限制 | `guides/operations.md` |
| 新增/删除文档 | `README.md` 索引 |

## 术语与决策

- 术语变化或新增术语：更新根目录 `GLOSSARY.md`。
- 难以逆转、且未来读者会问“为什么”的决策：新增 `docs/adr/`，
  不要在文档里重复论证。

## 完成前

- 相对链接全部有效。
- 每篇 `docs/webrtc_sfu/**/*.md`（根 README 除外）都在 `README.md` 索引里。
- `tools/docs/check-links.py` 通过。
