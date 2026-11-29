# 实施陷阱（踩过的坑，实施者必读）

媒体面契约层面的坑见 `zlmediakit-code-map.md` 的 Risks and gotchas 一节
（错误匹配用子串、API 错误多为 HTTP 200、delete 用裸状态码、hook 响应
`{"code":0}` 硬契约、vhost 归一化三处一致、resolved=false 不触发回滚、
不要用注销事件等 takeover 释放……）。本文件是**工程流程**层面的坑。

## git / worktree

- **根 `.gitignore` 的 `*.mod`（Fortran）会吞掉 `go.mod`**。已加 `!go.mod`
  反选；新 Go 模块目录若发现 `go.mod` 不进 git，先查 `.gitignore`。
- **worktree 共享主仓 `.git/config`**：在任何 worktree 里 `git config` 改的是
  全局同一份；子模块 URL override 想清楚再写。别跑 `git submodule sync`
  （会用 `.gitmodules` 的 gitee URL 覆盖 override）。
- **worktree 里裸 `git submodule update --init` 会失败**（gitee 403）。
  用 `file://` 指向主仓已检出的子模块 + `protocol.file.allow=always` 配方，
  见 `zlmediakit-code-map.md` §9。Go 票通常根本不需要子模块。
- 实施者的 worktree 里**不许切分支**；集成分支在主 worktree 检出。
- **不许 `git clean -fdx`**（会清掉别的票的构建产物/venv）。
- 切片提交前 `git merge --ff-only feature/webrtc_sfu_go` 同步集成 tip；
  最终报告前 `git merge feature/webrtc_sfu_go`（允许非 ff）。

## 测试

- **`count_log` 只扫 `work/'logs'`**：MediaServer stdout 与文件双写，扫全目录
  会把同一行数两遍（`test_webrtc_sfu.py:171-189`）。
- **`[seat=1] source_switch` 是集成测试数的子串**：新日志行若是该子串的超串
  就会被误计（见代码地图 Risks #1）。reconcile 换源日志已定为
  `[seat=<N>] reconcile source_switch rtp_id=<rtp_id>`，别改回去。
- **`http.maxReqSize` 默认 40960 装不下 9 人全满 offer**：测试配置一律 131072。
- Go 工具链在 `/usr/local/go/bin`，不在默认 PATH：命令前加
  `PATH=$PATH:/usr/local/go/bin`。
- 端到端测试的 Python venv 在 `.venv/`（已建，含 pytest 与集成测试依赖）。

## 语义红线

- `resolved=false` 是合法的晚发发布者状态，**不是失败，不触发回滚**（ADR-0003）。
- 回滚只在网络失败 / 非 200 / 结构校验失败 / hook 拒绝时触发（spec Rollback 段）。
- 术语按 `GLOSSARY.md`：Member=人（WS 客户端），Seat=媒体面绑定的转发位。
  二者不许混用（source_switch 的 rtp_id 是 Seat 侧概念）。
