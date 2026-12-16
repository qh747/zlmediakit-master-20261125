# AGENTS.md

整体地图与硬门禁。操作步骤按任务打开 `docs/agents/` 下的分类文件，不要把步骤堆回本文件。

## Agent skills

### Issue tracker

Issues and specs live as local markdown under `.scratch/<feature>/` (gitignored). See `docs/agents/issue-tracker.md`.

### Review intake

外部评审报告（OCR 产物、人工评审、其他 agent 的结论）接入流程前必须逐条核实（verified / partially-verified / refuted），核实后才立票。See `docs/agents/review-intake.md`.

### Worktrees

子代理在 `git worktree` 里并行工作前先读 `docs/agents/worktrees.md`：子模块为空要 `cp -a` 从主工作区补、子模块 `.git` 的相对 gitdir 失效要改绝对路径，修法都在那份文档里。

### Triage labels

Five canonical triage roles, label strings identical to their names. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: one `GLOSSARY.md` plus `docs/adr/` at the repo root. See `docs/agents/domain.md`.

### Coding standards

`CODING_STANDARDS.md`（仓库根）是评审 agent 的判断题规则，评审时读。写注释的 agent 也读它：双语、人话、不指向 markdown 或 ADR 编号；写"与 X 常量对齐"时先核对定义值。

### Patch ledger

改 `src/` `server/` `webrtc/` `conf/config.ini` 或媒体面测/CI，或改动基线已有文件时：同一次提交更新 `docs/patch/media-plane-vs-upstream.md`（条目口径与维护规则见该文件）。

## Documentation

`docs/webroom/` 是 webroom 会议的长期文档入口。凡改动涉及
`webrtc/**`、`golang/signaling/**`、`www/webroom/**`、`server/WebApi.*`
的 webroom 端点、`conf/config.ini` 的 webroom hook/`maxReqSize`、`tests/**` 的 webroom 测试，
必须在同一次改动中更新受影响文档，
并在 `docs/webroom/README.md` 索引中登记新增/删除的文档。

改动类型到文档的映射、术语与 ADR 的更新规则见 `docs/agents/docs.md`。
纯文档改动不触发本条；不改变外部行为且不改变 `internals/` 文件/函数地图的
内部重构，也不触发。

## Git hard guards

两个 remote，权限不对称：**upstream 只读，origin 只写。**

| remote | 角色 | 拉取 | 推送 |
| --- | --- | --- | --- |
| `origin` | 自有仓库 `qh747/zlmediakit-master-20261125` | 是 | **唯一可推送目标** |
| `upstream` | ZLMediaKit 官方基线 `ZLMediaKit/ZLMediaKit` | 是 | **永不推送** |

禁止：`git push upstream ...`（含 force / no-verify / tag）；向非 `origin` 的 remote 推送；修改 upstream 仓库内容（issue、PR、label、release 等，除非用户明确要求）。

| 分支 | 角色 |
| --- | --- |
| `master` | 发布分支。只合并已验证分支。不直接提交，不直接裸推 |
| `feature/develop` | 日常开发。直接提交与推送 |
| `feature/merge_upstream` | 只用于合入 `upstream/master`，不写业务代码 |

发版推 `master` 必须：`MLK_RELEASE_PUSH=1 git push origin master`。
新克隆跑 `tools/git-baseline/setup.sh`。机制见 `docs/agents/git-remotes.md`。

`upstream/master` 已有的文件，改之前必须先得到维护者许可。把这类改动还原时，该处注释、空行、空格与 upstream 逐字节一致。

## Task pointers

- 合基线、同步 `upstream/master`：`docs/agents/merge-baseline.md`（编译验证见 `docs/agents/verify-build.md`）
- 编译验证、`MediaServer`、子模块换源：`docs/agents/verify-build.md`
- CI 触发矩阵、docker 勿加回 `push`：`docs/agents/ci.md`
- 打/推 `RELEASE` tag、排序：`docs/agents/tag.md`（历史例外见 `docs/agents/git-baseline.md`）
- 推送前检查：`docs/agents/push.md`
- remote / 钩子 / master 推送防线细则：`docs/agents/git-remotes.md`
