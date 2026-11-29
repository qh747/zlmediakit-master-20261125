# 09: SFU 集成 workflow 补最小权限声明

**What to build:** `linux_webrtc_sfu` workflow 的 GITHUB_TOKEN 权限固定为 `contents: read`，不再随仓库默认设置浮动。该 workflow 只做读代码、编译、跑集成测试，不需要任何写权限。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] workflow 顶层声明 `permissions: contents: read`
- [ ] 触发范围、并发取消、超时与既有步骤全部不变

## Comments
