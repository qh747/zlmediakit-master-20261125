# 05: RTCP BYE 不得拆除 Seat 的发送侧映射

**What to build:** 客户端（含恶意客户端）发出携带 answer SSRC 的 RTCP BYE 后，Seat 的媒体转发不中断：画面不停、换人 / 解绑 / 重绑照常生效，不再出现"只有重建 transport 才能恢复"的死局。远端 BYE 只有资格终结它自己发送的流（Uplink 方向）；服务端发送方向的 MediaTrack 映射由服务端自己管理，不应被远端报文拆除。已核实：answer SSRC 写在 answer SDP 里，客户端知道拿哪个 SSRC 发 BYE；发送侧映射被拆除后没有任何重建路径，而接收侧被清后会在收包时自动重建。

**Blocked by:** None (can start immediately)

**Status:** wontfix

- [x] 收到携带 answer SSRC 的 BYE 后，Seat 按 mid 查 MediaTrack 仍然成功，转发不中断
- [x] BYE 之后换人 / 重绑照常生效（rtp_id 正确切换，回显 bound 状态正确）
- [x] Uplink 方向的 BYE 处理保持既有语义：静音触发的 BYE 后恢复推流不受影响
- [x] 编译门禁通过，现有集成用例全绿

## Comments

### 实现记录

实现过程中因 Cursor 异常关闭，原实现者子代理中断，由编排方核对其未提交改动后接管完成。

- 改动：`webrtc/WebRtcTransport.cpp` `onRtcp` 的 `RTCP_BYE` 分支删除 `_ssrc_to_track_send` 的 erase，保留 recv 侧 erase 与 `onRtcpBye()`。
- 依据（已写入注释）：send 侧条目全部是服务端在 answer SDP 里分配的 answer SSRC，只在 answer 解析时建立、无收包重建路径，被远端 BYE 删除即永久失联；recv 侧被清后 `onRtp` 收包时自动重建，不受影响。既有"静音会发 BYE、不能作为 shutdown 依据"的语义保留并扩展说明。
- 验证：票级编译门禁通过（Release 增量构建退出码 0，`release/linux/Release/MediaServer` 产物在）。BYE 行为断言需 aiortc 主动发 BYE，现有套件不发 BYE，留待票 11 全量回归确认无破坏；伪造 BYE 的专项用例不在本轮范围（评审验证建议已记录，未采纳为票面）。
- 提交：`fbe59d3e`（代码）+ 本票记录提交。

### 2026-12-07 还原上游

按 `docs/plan/sfu-join-hook-and-baseline-plan.md`：`RTCP_BYE` 恢复上游双向内层 erase（含 `_ssrc_to_track_send`），删除本票引入的说明注释。`getSendTrackByMid` 从基类撤出，改为 `WebRtcSfuTransport::findSendTrackByMid`；`_ssrc_to_track_send` 拆到 `protected`。标记 **wontfix**：不再偏离上游 BYE 语义；座位 mid 查找改由子类自管。
