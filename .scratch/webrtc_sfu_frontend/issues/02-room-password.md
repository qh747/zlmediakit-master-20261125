# 02: 房间口令

**Status:** done (commit 23faec4f)

**What to build:** `join` 携带口令，服务端在分配座位之前校验；口令为空表示该部署不校验。

对使用者可见的效果：部署方设了口令之后，拿不到口令的人进不了会议室；本地开发不设口令时流程与今天
完全一致，不需要改动任何调用方。

**Blocked by:** None (can start immediately)

- [ ] `ClientMessage` 增加 `token` 字段；缺省为空串
- [ ] 新增配置项 `room_password`，flag 与同名环境变量，风格与既有 `max_peers` 一致
- [ ] 配置为空串时跳过校验，行为与今天一致
- [ ] 校验发生在分配座位之前；失败不占用座位、不创建 transport、不产生任何媒体面请求
- [ ] 新增错误码 `AUTH_FAILED`，在 `join_reject` 上返回
- [ ] 口令错误与口令缺失返回同一个错误码与同一条文案（不得区分「错」与「空」，否则成了探测手段）
- [ ] 启动时校验：口令非空但长度小于 4 时拒绝启动并给出明确原因
- [ ] 假媒体面接缝覆盖：正确口令通过、错误口令被拒、未配置口令时任意值通过、被拒后座位仍可用
- [ ] 设计文档 §5.3 的 `join` 报文示例已加入 `token`
- [x] 设计文档 §6.3 的错误码表已加入 `AUTH_FAILED`

## Comments

### 2026-11-30 完成

commit `23faec4f`。`go test ./...` 全绿，端到端脚本对真 `MediaServer` 通过。

**票面漏了一个真实的漏洞，实现时补上。** 票面只要求「校验发生在分配座位之前」，
但 `handleJoin` 在分配座位之前还有一个分支：takeover。它只凭 `user_id` 调
`rooms.Depose`，成功后会 `prior.conn.Close()` 掉原连接。把口令校验放在座位分配
之前、takeover 之后，等于完全没有校验——知道某个在线成员 `user_id` 的人不用口令
就能顶掉对方的座位。校验因此放在 `joined` 检查之后的第一个分支，早于 takeover。

反向验证：把校验挪到 takeover 之后，`TestTakeoverRequiresPassword` 立刻报
`got {Method:join_accept ...}, want AUTH_FAILED on a takeover attempt`。这条用例
是有效的。

另外两处实现选择：

- **`crypto/subtle.ConstantTimeCompare` 而非 `==`。** 口令是共享密钥，未认证客户端
  可以无限次尝试，`==` 会在第一个不同字节处提前返回，泄漏匹配前缀长度。
- **`RejectedJoinCarriesOneIndistinguishableFailure` 比较结构与文案的全等**，不是
  分别断言 `Code`。分别断言只能证明两边都是 `AUTH_FAILED`，证明不了文案相同；用
  结构比较才锁住「不可区分」这条要求。

**验收命令的一个坑（与本次改动无关，但我踩了）。** `build/` 的 `CMAKE_BUILD_TYPE`
为空，`cmake --build build` 只更新 `release/linux/Debug/`。`Release/` 那份是 11-28
的旧产物，用它跑端到端会在 `check_seat_bind_api` 报 `KeyError: 'resolved'`——因为
`resolved` 字段是 11-30 才加进 C++ 的。用 `Debug/MediaServer` 跑即通过，不要把它
误判成回归。
