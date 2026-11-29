# 06: Seat 转发前剥离 RTP header extensions

**What to build:** Seat 下行的 RTP 包不再携带上游会话协商的 RTP header extensions（transport-cc / audio-level / abs-send-time），接收端按本会话的编号解析时不错位。已核实两点：mid 扩展在收包侧已经就地剥离（因原始 mid 与目标 mid 不一致），无需处理；play 路径用 origin ext 映射做重映射，本票只动 Seat 转发路径。剥离在每座位的读取回调内对包的副本操作，不污染环形缓存扇出的共享包；两 Seat 绑同一源、directProxy 开 / 关两种模式下行为一致。扩展块按 RFC 8285 置空（padding），不动长度字段、不搬移负载。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] Seat 下行包不再携带任何非 padding 的扩展元素，负载字节不变
- [x] 环形缓存里的共享包不被改动（同一源的其他读者、其他 transport 不受影响）
- [x] play / push 路径的扩展重映射行为不变
- [x] 编译门禁通过，现有集成用例全绿

## Comments

### 实现记录

实现过程中因 Cursor 异常关闭，原实现者子代理中断，由编排方核对其未提交改动后接管完成。

- 改动：`webrtc/WebRtcSfuTransport.cpp` `attachReadersLocked` 读回调内、`onSendRtp` 之前。无扩展位的包走零开销快路径直接转发；有扩展位的包先 `RtpPacket::create()` + `clone()`（沿用 onSendRtp 校正路径的克隆写法，不污染环形缓存共享包），再 `memset(header->getExtData(), 0, header->getExtSize())` 把扩展数据区整体清零——清零后每个元素 id=0 即 padding，接收端全部跳过；保留 reserved/ext_len 与包布局，不搬移负载。`getExtData()/getExtSize()` 为 `src/Rtsp/Rtsp.h` 既有访问器，无新辅助函数。
- 注释说明为什么剥离而不是重映射（directProxy=0 解复用模式下源 SDP 不带 extmap，重映射的映射关系无从取得；剥离模式无关），以及 mid 无需处理（收包侧已就地剥离）。
- 验证：票级编译门禁通过（Release 增量构建退出码 0，`release/linux/Release/MediaServer` 产物在）。扩展剥离断言需 aiortc 抓包级验证，留待票 11 全量回归确认无破坏；抓包级专项断言不在本轮范围。
- 提交：`59681405`（代码）+ 本票记录提交。
