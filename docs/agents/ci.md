# CI 触发矩阵

Diátaxis：**reference**。

触发：推分支前判断会跑哪些 workflow，或改 `.github/workflows`。
权威环境源仍是各 workflow 的 `on:`；本文件是给 agent 的可读缓存。

各平台 workflow（`linux`、`android`、`codeql`、`linux_arm64`、`linux_py`、
`macos`、`macos_py`、`windows`、`windows_py`）的 `on:` 都是
`[push, pull_request]`：任意分支推送与 PR 都触发，**tag 推送也命中**。

| workflow | master | feature/develop | feature/merge_upstream | release/* |
| --- | --- | --- | --- | --- |
| `linux` `android` `codeql` `linux_arm64` `linux_py` `macos` `macos_py` `windows` `windows_py` | 触发 | 触发 | 触发 | 触发 |
| `docker` `docker_py` | 不触发 | 不触发 | 不触发 | 不触发 |
| `style` | 跳过 | 跳过 | 跳过 | 跳过 |

`issue_lint` 只由 issues 事件（`opened`）触发，与分支无关。

`docker` 与 `docker_py` 的 `on:` 只有 `workflow_dispatch`，任何事件都不自动触发。
它们会以 `zlmediakit/zlmediakit` 名义往官方 Docker Hub 推送，fork 上必然失败。
GitHub 设置页的 Disabled 与代码里的 `on:` 两层独立；可传播的是代码里的 `on:`。
不要给这两个文件加回 `push` / `pull_request`。

`style` 只在 `pull_request` 上跑。PR 是所有平台的完整门禁。

webroom 的 Go 测试、Python 集成脚本、浏览器套件与文档相对链接检查都没有 CI
workflow，只能本地执行。命令见 `docs/webroom/guides/testing.md`。
