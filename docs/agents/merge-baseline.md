# 合并基线

Diátaxis：**how-to**。

触发：同步或合入 `upstream/master`。硬门禁与分支角色见 `AGENTS.md`；编译验证步骤见 `verify-build.md`。

基线是 `upstream/master`。同步用脚本，不要手工 `merge`/`rebase`。脚本只在 `feature/merge_upstream` 上运行。

## 步骤

```sh
# 1. 从 master 切验证分支
git switch master && git pull
git switch -c feature/merge_upstream --track origin/master

# 2. 同步基线。脚本会拒绝在 master 或 develop 上运行
tools/git-baseline/sync-baseline.sh --check
tools/git-baseline/sync-baseline.sh

# 3. 编译验证，见 verify-build.md

# 4. 验证通过后合入 master
git switch master
git merge --no-ff feature/merge_upstream

# 5. 回流 develop，避免下次合并重复解决同一批冲突
git switch feature/develop
git merge feature/merge_upstream
```

`feature/merge_upstream` 从 `master` 切出，不从 `feature/develop` 切。验证对象只有基线的改动。
从 `master` 切新分支不继承追踪配置，`--track` 必须显式写。

## 脚本行为

- 当前分支不是 `feature/merge_upstream` 就直接退出，并打印正确流程。
- 同步前用 `git merge-tree --write-tree` 做冲突预检，不碰工作区与索引。
- 有冲突就停下并列出冲突文件，不替人解决。
- 分叉时默认 `merge`（`--rebase` 可改）。自有提交是叠在基线之上的功能，merge 保留「哪些是我们的」，且不重写自有 SHA。
- 无分叉时用 `--ff-only` 快进。
- 同步后报告子模块 SHA 与 tag 变化。

完成标准：脚本退出 0，且按 `verify-build.md` 编译与产物检查通过，再执行步骤 4–5。
