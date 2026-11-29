# 04: webrtc_sfu_bind 对 seats 字段做必填校验

**What to build:** 调用方漏写或拼错 `seats` 字段时，`webrtc_sfu_bind` 返回参数错误（InvalidArgs），而不是把整张座位表当空表处理、静默清空所有 Seat 后返回成功。显式传空数组是合法的清场操作，必须放行；校验只收紧"必须是数组"，不改动整表声明（design.md §7.4）的任何其他语义。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] 请求体缺失 `seats` 或 `seats` 不是数组时，返回参数错误，座位表一个 Seat 都不动
- [ ] 显式传 `seats: []` 仍然生效：全部 Seat 解绑为空置，正常回显
- [ ] 既有绑定 / 换人 / 解绑行为不变，回显的 bound / resolved 语义不变（现有集成用例全绿）

## Comments
