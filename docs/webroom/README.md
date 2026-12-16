# WebRTC webroom 会议

这里是 webroom 会议的长期文档。房间状态在 Go 信令服务里。媒体面只按 `mid` 转发，不知道 Room。术语以仓库根目录的 [GLOSSARY.md](../../GLOSSARY.md) 为准。

改了 webroom 行为之后要改哪一篇，见 [docs/agents/docs.md](../agents/docs.md)。

## 先读哪一篇

1. [架构](overview/architecture.md) 说明一次协商、信令面和媒体面的边界。
2. [功能与非目标](overview/features.md) 列出页面上做得到和做不到的事。
3. [信令协议](reference/signaling-protocol.md) 和 [媒体面接口](reference/media-plane-api.md) 是字段表。
4. [部署](guides/deployment.md)、[排障与容量](guides/operations.md)、[测试](guides/testing.md) 是操作步骤。
5. [媒体面内部](internals/media-plane.md)、[信令服务内部](internals/signaling-service.md)、[前端](internals/frontend.md) 是实现。
6. [资料](overview/resources.md) 收集 ADR、源码入口和外部标准。

## 索引

- [架构](overview/architecture.md)
- [功能与非目标](overview/features.md)
- [资料](overview/resources.md)
- [信令协议](reference/signaling-protocol.md)
- [媒体面接口](reference/media-plane-api.md)
- [部署](guides/deployment.md)
- [排障与容量](guides/operations.md)
- [测试](guides/testing.md)
- [媒体面内部](internals/media-plane.md)
- [信令服务内部](internals/signaling-service.md)
- [前端](internals/frontend.md)

## 最短启动

在仓库根目录编译媒体面。完成标准见 [验证编译](../agents/verify-build.md)。

```sh
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j"$(nproc)"
```

再编译信令服务。已有的 `sigConf.ini` 不会被覆盖。

```sh
golang/signaling/scripts/build.sh Release
```

启动前确认三件事。`conf/config.ini` 里 `[http] maxReqSize` 是 `131072`。`[hook] enable=1`，并且 `on_room_join`、`on_stream_changed`、`on_server_started` 指向信令服务（样本里这三条是空的，要按部署文档填上）。`release/linux/Release/sigConf.ini` 里的 `media.url` 和 `media.secret` 对得上媒体面。字段说明在 [部署](guides/deployment.md)。

然后先起 `release/linux/Release/MediaServer`，再起信令服务。

```sh
golang/signaling/scripts/run.sh
```

浏览器打开信令服务的地址（模板里是 `http://127.0.0.1:8080/`）。用房间名、用户名和 4 到 32 位字母或数字的口令入会。创建房间的那个人写下的口令，就是这间 Room 之后的口令。
