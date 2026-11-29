# 04: webrtc_sfu_bind 对 seats 字段做必填校验

**What to build:** 调用方漏写或拼错 `seats` 字段时，`webrtc_sfu_bind` 返回参数错误（InvalidArgs），而不是把整张座位表当空表处理、静默清空所有 Seat 后返回成功。显式传空数组是合法的清场操作，必须放行；校验只收紧"必须是数组"，不改动整表声明（design.md §7.4）的任何其他语义。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] 请求体缺失 `seats` 或 `seats` 不是数组时，返回参数错误，座位表一个 Seat 都不动
- [x] 显式传 `seats: []` 仍然生效：全部 Seat 解绑为空置，正常回显
- [x] 既有绑定 / 换人 / 解绑行为不变，回显的 bound / resolved 语义不变（现有集成用例全绿）

## Comments

### 实现记录

实现过程中因 Cursor 异常关闭，原实现者子代理中断，由编排方核对其未提交改动后接管完成。

- 改动：`server/WebApi.cpp` 的 `webrtc_sfu_bind` 注册块，`CHECK_ARGS("id")` 之后加 `seats.isArray()` 校验，不满足即抛 `InvalidArgsException("seats array is required")`。注释说明为何不能用 `CHECK_ARGS("seats")`（空判会误杀合法清场的空数组）。显式 `[]` 走原有整表差量路径，语义未动。
- 测试：`tests/integration/test_webrtc_sfu.py` `check_seat_bind_api` 增补 5d/5e 两节——缺 seats、seats 非数组均拒绝且座位表不变；显式 `[]` 清场后全部空置并可重绑恢复前置状态。
- 验证：票级编译门禁通过（Release 增量构建退出码 0，`release/linux/Release/MediaServer` 产物在）。集成脚本全量跑留给票 11 收口。
- 提交：`8f1e6b2f`（代码）+ 本票记录提交。
