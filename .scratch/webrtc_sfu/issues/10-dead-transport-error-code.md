# 10: transport 已销毁时座位接口返回错误而非空成功

**What to build:** transport 已消失时，`webrtc_sfu_bind` / `webrtc_sfu_info` 返回带 `code` / `msg` 的错误对象（复用现有错误通道），调用方能区分"座位表是空的"与"transport 没了"，不再把空表当成功回显。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] transport 已销毁时两个接口都返回带 code / msg 的错误对象，不再回 code 0 + 空 seats
- [ ] transport 存活时回显格式不变（含 bound / resolved 正交语义与 stream 回显）
- [ ] bind 路径已有的参数错误透传继续工作

## Comments
