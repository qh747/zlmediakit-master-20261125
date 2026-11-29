# 09: SFU 集成 workflow 补最小权限声明

**What to build:** `linux_webrtc_sfu` workflow 的 GITHUB_TOKEN 权限固定为 `contents: read`，不再随仓库默认设置浮动。该 workflow 只做读代码、编译、跑集成测试，不需要任何写权限。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] workflow 顶层声明 `permissions: contents: read`
- [x] 触发范围、并发取消、超时与既有步骤全部不变

## Comments

- 分支 `ticket/fix09-ci-perms`（基于 `feature/webrtc_sfu_fix`，b677d34c）。
- 改动：`.github/workflows/linux_webrtc_sfu.yml` 在 `on:` 段之后、`jobs:` 之前新增顶层 `permissions: contents: read`，附 3 行中英双语注释说明最小权限理由（该 workflow 只读代码、编译、跑测试，无需写权限；权限随仓库默认浮动是不必要攻击面）。顶层声明覆盖文件内唯一 job，未加 job 级重复声明。
- 未动 `docker.yml` / `docker_py.yml` 及其他任何 workflow。
- 验证：`yaml.safe_load` 解析通过，且断言 `d['permissions'] == {'contents': 'read'}` 成立；`git diff --stat` 确认净改动 8 行（6 行注释 + `permissions:` + `contents: read`），无其他内容变化。
- 提交：`ci(sfu): linux_webrtc_sfu 声明最小权限 contents: read`，只含本票改动；随后 `git merge feature/webrtc_sfu_fix` 对齐。
