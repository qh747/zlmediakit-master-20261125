# 06: Seat 转发前剥离 RTP header extensions

**What to build:** Seat 下行的 RTP 包不再携带上游会话协商的 RTP header extensions（transport-cc / audio-level / abs-send-time），接收端按本会话的编号解析时不错位。已核实两点：mid 扩展在收包侧已经就地剥离（因原始 mid 与目标 mid 不一致），无需处理；play 路径用 origin ext 映射做重映射，本票只动 Seat 转发路径。剥离在每座位的读取回调内对包的副本操作，不污染环形缓存扇出的共享包；两 Seat 绑同一源、directProxy 开 / 关两种模式下行为一致。扩展块按 RFC 8285 置空（padding），不动长度字段、不搬移负载。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] Seat 下行包不再携带任何非 padding 的扩展元素，负载字节不变
- [ ] 环形缓存里的共享包不被改动（同一源的其他读者、其他 transport 不受影响）
- [ ] play / push 路径的扩展重映射行为不变
- [ ] 编译门禁通过，现有集成用例全绿

## Comments
