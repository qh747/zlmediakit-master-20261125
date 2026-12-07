# Git 基线历史与例外

Diátaxis：**explanation**（历史）+ 少量 how-to（重命名）。

从 `docs/agents/tag.md` 或 `AGENTS.md` 的 tag 指针按需打开。现行硬规则在 `AGENTS.md`；现行打 tag 步骤在 `tag.md`。

## V1.0.0 是唯一的历史特例

`RELEASE-V1.0.0-20261126` 指向 `5db25916`，也就是当时的 `upstream/master`，不指向本地 `master`。
当时二者源码零差异，`git diff` 里 0 个 `.cpp` / `.h` 文件，编出的二进制相同。

`V1.1.0` 起必须打在 `master` 上。
若照抄 V1.0.0 的做法指向基线 tip，那个 tag 会不包含本项目的工作。

这条特例的代价：检出 `5db25916` 的人拿不到 `githooks/` 与 `AGENTS.md`。
git 对不存在的 `core.hooksPath` 静默通过，提交退出码仍是 0，所以那个工作区没有任何推送防护。
只在该 tag 上做只读构建，不要在它的工作区里推送。

## 重命名远端已有 tag

旧 tag 已在远端时，四步。
`git push --tags` 不会删除远端旧 tag。

```sh
# 1. 在目标 commit 上建新 tag。写死 SHA，不要写 master
git tag -a RELEASE-V1.0.0-20261126 5db25916 \
  -m "基于 ZLMediaKit 基线 master 5db25916 的构建快照"

# 2. 删本地旧 tag
git tag -d v20261125

# 3. 推新 tag。这一步会触发常见 workflow
git push origin RELEASE-V1.0.0-20261126

# 4. 删远端旧 tag。必须显式 refspec
git push origin :refs/tags/v20261125
```

第 4 步的 `(delete)` 前缀会被钩子跳过。
若钩子没跳过它，旧 tag 永远删不掉。

回滚按相反顺序：删新 tag（本地与远端），在 `5db25916` 上重建旧的 annotated tag，推回远端。

## 已知绕过方式

| 绕过 | 后果 | 防线 |
| --- | --- | --- |
| `git push --no-verify` | 跳过 `githooks/pre-push`，畸形 tag 能推上去 | 只能靠服务端 tag ruleset |
| GitHub 分支保护 | 不覆盖 tag，是独立特性 | 需单独配 tag ruleset |

同一天发第二个修订会撞名，报 `already exists`。
格式无法表达同日第二版，需要升 PATCH 号，或者显式 `-f` 覆盖并说明原因。
