# webroom 入会走 `on_room_join`，座位绑定走 `CHECK_SECRET`

## Status

Accepted（取代 ADR-0002 中「入会靠 `on_publish`、bind 靠 `on_room_bind`」的鉴权方式；人数上限仍归信令服务的结论不变）

> **修订（2026-12-10）**：后果里「`webRoomInfo` 仍不校验 secret（只读排障）」作废。`POST /index/api/webRoomInfo` 只认该 transport 的 `deleteRandStr()`：先按 `id` 查找，找不到的错误形状不变；token 不匹配回 HTTP 401，正文 `token incorrect`。不接受全局 api secret 代替 token。运维后果：仅凭 api secret 不能再查询他人 transport。这个接口面向持有成员 token 的自查与测试。
>
> **修订（2026-12-10）**：随包样本把 `on_room_join`、`on_stream_changed`、`on_server_started` 留空，因此打开 `[hook] enable` 不再向 `127.0.0.1:8080` 发请求。`on_room_join` 为空仍然表示允许入会。会议部署按部署文档填写这三条 URL。上面的决定不变。

## Context

入会入口仍是 `POST /index/api/webrtc?type=room`，该接口不校验 secret。原先借用 `on_publish`（`push_plugin`）做入会闸门，并用 `on_room_bind` 校验「这次 bind 是不是本进程发的」。两套 hook 回包约定并存（`code!=0` vs `code:0` + `err`），且 `on_server_keepalive` / `liveness` 没有任何生产消费者。

## Decision

1. 专用入会 hook `on_room_join`（`kBroadcastRoomJoinAuth`），判据仍是 `PublishGate(app, stream)`；webroom 不再触发 `on_publish`。
2. 插件注册名仍为 `room`，工厂换成 `room_plugin`（建源逻辑与 `push_plugin` 同形、各一份）。
3. `/webRoomBinding` 删除 bind hook，改用 `CHECK_SECRET()`；信令 `Bind` 带 secret。
4. 删除 `on_server_keepalive`、`liveness`、`bindGate`；媒体面 hook 从 5 个降到 3 个（join、stream_changed、server_started）。
5. 全仓 hook 业务拒绝统一为 `code != 0`。

## Consequences

- 入会唯一闸门是 `on_room_join`；未配置则放行（与其它 hook 一致）。
- bind 鉴权范围是全局 `api_secret`，不再表达「这场会议谁能改座位表」——接受该折中以换掉进程内 in-flight 集合。
- 信令服务不再感知媒体面存活（spec story 30 放弃）。媒体面挂死未重启时，只能由下一次 `Negotiate` 失败暴露；房间清理仍靠 `on_server_started`。
- `push_plugin` 与 `room_plugin` 建源体双份复制，后续改动需同步。
- `webRoomInfo` 不认全局 api secret，只认该 transport 的 token。见文首 2026-12-10 修订。仅凭 api secret 不能查询他人 transport。
- 入会响应仍带 `token`，供 `delete_webrtc` / takeover / 回滚使用。
