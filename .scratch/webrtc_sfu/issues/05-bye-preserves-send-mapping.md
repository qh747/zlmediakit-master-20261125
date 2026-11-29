# 05: RTCP BYE 不得拆除 Seat 的发送侧映射

**What to build:** 客户端（含恶意客户端）发出携带 answer SSRC 的 RTCP BYE 后，Seat 的媒体转发不中断：画面不停、换人 / 解绑 / 重绑照常生效，不再出现"只有重建 transport 才能恢复"的死局。远端 BYE 只有资格终结它自己发送的流（Uplink 方向）；服务端发送方向的 MediaTrack 映射由服务端自己管理，不应被远端报文拆除。已核实：answer SSRC 写在 answer SDP 里，客户端知道拿哪个 SSRC 发 BYE；发送侧映射被拆除后没有任何重建路径，而接收侧被清后会在收包时自动重建。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] 收到携带 answer SSRC 的 BYE 后，Seat 按 mid 查 MediaTrack 仍然成功，转发不中断
- [ ] BYE 之后换人 / 重绑照常生效（rtp_id 正确切换，回显 bound 状态正确）
- [ ] Uplink 方向的 BYE 处理保持既有语义：静音触发的 BYE 后恢复推流不受影响
- [ ] 编译门禁通过，现有集成用例全绿

## Comments
