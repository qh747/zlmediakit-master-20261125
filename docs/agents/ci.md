# CI 触发矩阵

Diátaxis：**reference**。

触发：推分支前判断会跑哪些 workflow，或改 `.github/workflows`。
权威环境源仍是各 workflow 的 `on:`；本文件是给 agent 的可读缓存。

推 `feature/develop` 跑 `linux` 与 `linux_webrtc_sfu`。其余平台在 PR 时跑。
矩阵由 `.github/workflows/*.yml` 的 `on.push.branches` 直接决定；`linux_webrtc_sfu` 另有 `on.push.paths`，只在改到 `src/**` `webrtc/**` `server/**` `tests/**` `cmake/**` `conf/config.ini` `CMakeLists.txt` `golang/webrtc_sfu/**` `www/webrtc/**` `www/webrtc_sfu/**` 或它自己时才跑。`pull_request` 不过滤路径。
`docs` 在 `push` 和 `pull_request` 上都带 `paths`，只在改到 `docs/**`、`AGENTS.md`、`tools/docs/**` 或 `.github/workflows/docs.yml` 时跑，只执行 `python3 tools/docs/check-links.py`。

| workflow | master | feature/develop | feature/merge_upstream | release/* |
| --- | --- | --- | --- | --- |
| `linux` | 触发 | **触发** | 触发 | 触发 |
| `linux_webrtc_sfu` | 触发 | **触发**（仅命中 `paths` 时） | 触发 | 触发 |
| `android` `codeql` `linux_arm64` `linux_py` `macos` `macos_py` `windows` `windows_py` | 触发 | 跳过 | 触发 | 触发 |
| `docker` `docker_py` | 不触发 | 不触发 | 不触发 | 不触发 |
| `docs` | 触发（仅命中 `paths` 时） | 触发（仅命中 `paths` 时） | 触发（仅命中 `paths` 时） | 触发（仅命中 `paths` 时） |
| `style` | 跳过 | 跳过 | 跳过 | 跳过 |

`docker` 与 `docker_py` 的 `on:` 只有 `workflow_dispatch`，任何事件都不自动触发。
它们会以 `zlmediakit/zlmediakit` 名义往官方 Docker Hub 推送，fork 上必然失败。
GitHub 设置页的 Disabled 与代码里的 `on:` 两层独立；可传播的是代码里的 `on:`。
不要给这两个文件加回 `push` / `pull_request`。

`style` 只在 `pull_request` 上跑。PR 是所有平台的完整门禁。
