# 功能与非目标

这一篇只列当前实现做得到和明确不做的事。字段见 [信令协议](../reference/signaling-protocol.md)。页面行为见 [前端](../internals/frontend.md)。

## 做得到

- 用房间名、用户名和口令入会。口令属于这间 Room，由创建者的 token 写下。见 [ADR 0008](../../adr/0008-room-password-owned-by-room.md)。
- 每个 Member 一条 `RTCPeerConnection`。换座、静音、关摄像头、换分辨率不再协商。
- 座位按 `seat_id` 识别。`mid` 连续，从 0 起。
- 断线后用同一 `user_id` 和正确口令 Takeover，回到原来的 Seat。
- 协商被拒（error 帧）会回到入会屏并写出原因，按钮随表单复位后可重新入会。协商完成前的 error（含还没入会的）一律如此；已协商完成的会中失败仍是 toast。
- 收到 `join_accept` 之后套接字断开（包括还在等设备授权、offer 还没完成）回到入会屏，文案是「与信令服务的连接已断开」。`join_accept` 之前的断开仍是连接错误或超时。
- 第一位 Member 成为 Host。离开时按加入顺序传给下一位。Host 可以把 Host 转给房间里的另一位，录制进行中不能转，停录后恢复。
- Host 可以禁止别人的麦克风、摄像头，或两者。对方可以从自己的底栏再打开。Host 也可以发 `host_unmute` 把指定的一路恢复。
- Host 可以录制一路 Member 的上行，包括自己的。同一房间同时只有一路。停止后，Host 在侧栏看到这个上行文件的预览和下载。文件不是混流后的会议室画面。下载链接不永久：发出起 24 小时过期，房间销毁后随之回收，失效后的请求回 404。
- 聊天走入会时协商好的那条 DataChannel。同一条通道也携带麦克风和摄像头的开关自报。
- 会议页有网格、两人时的角上小窗、三人及以上的本地 Pin、可拖宽的 Sidebar。窄于 900px 时 Sidebar 变成抽屉。
- 远端 Tile 有说话描边和信号格。本地信号格来自发送端统计。

## 明确不做

- 不混流。每个下行 Seat 是对方的原始上行。
- 不共享屏幕。页面没有 `getDisplayMedia`。
- 会中套接字断开后不保留原来的 `RTCPeerConnection`。恢复靠重新入会和 Takeover。
- 座位上限是 `max_peers`，配置范围是 2 到 9，默认 9。超出回 `ROOM_FULL`。
- 一个房间不能同时录两路，也不能在录着的时候把目标换成另一个人，也不能在录着的时候转主持。
- Pin、网格和演讲视图只存在于这一台浏览器里，不进信令。
- 舞台不自动跟着正在说话的人移动。
- WebSocket 错误码是字符串，没有数字码。
- 信令服务不限制 WebSocket 帧的字节数，也不限制房间个数。offer 的字节上限在媒体面的 `[http] maxReqSize`。
- 不支持 simulcast。offer 让 answer 带上 `rtp_rids` 或 `rtp_ssrc_sim` 时，DTLS 完成后、写上行 SDP 之前先关掉传输（清上行源并从管理器摘掉），再用 `CHECK` 关掉当前套接字。会议页自己的 offer 不带 simulcast。
