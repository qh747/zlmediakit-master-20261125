# 07: on_sfu_bind hook 返回值注释与实际约定对齐

**What to build:** hook 作者读到的注释与实际行为一致。`on_sfu_bind` 的拒绝依据是"返回体 err 非空即拒绝"（ADR 0002 约定）；注释不再声称"与 on_publish 的约定一致"——on_publish 只认 `code != 0`、从不读 `err`，两套约定并存的事实要写明，避免按 on_publish 约定实现的 hook 服务在返回体附带 `err` 信息时被误判为拒绝。行为零变更。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] 注释准确表述 err 约定并指向 ADR 0002，不再声称与 on_publish 一致
- [ ] hook 放行 / 拒绝行为与改动前完全一致（含 `{"code":0,"err":"x"}` 仍拒绝）
- [ ] config.ini 中 on_sfu_bind 的说明保持现状（已准确），不改任何行为

## Comments
