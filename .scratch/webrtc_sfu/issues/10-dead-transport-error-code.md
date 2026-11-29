# 10: transport 已销毁时座位接口返回错误而非空成功

**What to build:** transport 已消失时，`webrtc_sfu_bind` / `webrtc_sfu_info` 返回带 `code` / `msg` 的错误对象（复用现有错误通道），调用方能区分"座位表是空的"与"transport 没了"，不再把空表当成功回显。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] transport 已销毁时两个接口都返回带 code / msg 的错误对象，不再回 code 0 + 空 seats
- [x] transport 存活时回显格式不变（含 bound / resolved 正交语义与 stream 回显）
- [x] bind 路径已有的参数错误透传继续工作

## Comments

### 实现记录

实现过程中因 Cursor 异常关闭，原实现者子代理中断，由编排方核对其未提交改动后接管完成。

- 改动一：`webrtc/WebRtcSfuTransport.cpp` `bindSeatsAsync` / `getSeatInfoListAsync` 两处 `weak_self.lock()` 失败分支，回调从空数组改为 `{"code": -404, "msg": "webrtc sfu transport destroyed"}`，沿用文件内既有错误对象构造写法。注释说明：空数组是"座位没人坐"的合法成功语义，不能充当错误；-404 与 server 层 API::NotFound 语义对齐，webrtc 层不反向依赖 server 头文件（既有约束）。
- 改动二：`server/WebApi.cpp` `webrtc_sfu_info` 的回调补上与 bind 路径同口径的错误透传分支（`isObject() && isMember("code")` 即原样透传），正常数组仍进 `val["seats"]`。bind 路径本就有该透传，确认无需改。
- 验证：票级编译门禁通过（fix10 worktree 因缓存目录不完整重新 cmake 配置后构建，退出码 0，`release/linux/Release/MediaServer` 产物在）。"transport 已销毁"需时序竞态才可触发，集成测试难以稳定构造，两条路径（错误/正常）以代码推演核验；全量回归留票 11。
- 提交：`2168f68e`（代码）+ 本票记录提交。
