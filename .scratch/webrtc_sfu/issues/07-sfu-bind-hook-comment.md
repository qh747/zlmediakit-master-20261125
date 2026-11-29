# 07: on_sfu_bind hook 返回值注释与实际约定对齐

**What to build:** hook 作者读到的注释与实际行为一致。`on_sfu_bind` 的拒绝依据是"返回体 err 非空即拒绝"（ADR 0002 约定）；注释不再声称"与 on_publish 的约定一致"——on_publish 只认 `code != 0`、从不读 `err`，两套约定并存的事实要写明，避免按 on_publish 约定实现的 hook 服务在返回体附带 `err` 信息时被误判为拒绝。行为零变更。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] 注释准确表述 err 约定并指向 ADR 0002，不再声称与 on_publish 一致
- [x] hook 放行 / 拒绝行为与改动前完全一致（含 `{"code":0,"err":"x"}` 仍拒绝）
- [x] config.ini 中 on_sfu_bind 的说明保持现状（已准确），不改任何行为

## Comments

### 实现记录

实现过程中因 Cursor 异常关闭，原实现者子代理中断，由编排方核对其未提交改动后接管完成。

- 改动：`server/WebHook.cpp` `kBroadcastSfuBindAuth` 监听器 `do_http_hook` 回调处注释。原"与 on_publish 的约定一致"改为：code != 0 拒绝（HTTP 交互层判定），code == 0 时 err 非空亦拒绝；err 约定是 on_sfu_bind 自己的（指向 docs/adr/0002-sfu-auth-boundary.md），on_publish 只认 code、从不读 err，两套约定并存，按 on_publish 约定实现的 hook 服务在 code:0 响应里附带 err 会被误判拒绝。
- 验证：diff 确认仅注释行变动，逻辑行 `invoker(obj["err"].asString())` 原样。编译门禁通过（Release 增量构建退出码 0，MediaServer 产物在）。
- 提交：`edc8d028`（代码）+ 本票记录提交。
