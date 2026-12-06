# Worktrees: 子代理并行工作的子模块与 git 陷阱

Agents working in `git worktree` copies of this repo hit the same two traps every time. This is the fix, written once.

## 陷阱一：worktree 里 `3rdpart/*` 子模块是空的

`git worktree add` 不带子模块内容，编译无从谈起。从主工作区整目录拷贝即可（主工作区必须先 `git submodule update --init` 过）：

```sh
cp -a /path/to/main-worktree/3rdpart/. 3rdpart/
```

`build/` 目录不必拷。若主工作区子模块本身为空，先在主工作区 `git submodule update --init --recursive`（`.gitmodules` 指向 gitee，不可达时先 `cp .gitmodules_github .gitmodules && git submodule sync --recursive`，见 `docs/agents/verify-build.md`）。

## 陷阱二：拷贝来的子模块 `.git` 文件指向失效的相对路径

子模块的 `.git` 文件内容形如 `gitdir: ../../.git/modules/ZLToolKit`，是相对主工作区的路径。拷进 worktree 后相对基准变了，任何 `git` 命令对子模块都报 `fatal: not a git repository`。

修法：把 worktree 内每个 `3rdpart/*/.git` 的 gitdir 改写为指向主仓库 `.git/modules/...` 的**绝对路径**。一次 sed 可以做完：

```sh
MAIN=/path/to/main-worktree/.git
for m in ZLToolKit media-server jsoncpp pybind11; do
  echo "gitdir: $MAIN/modules/3rdpart/$m" > 3rdpart/$m/.git 2>/dev/null || true
done
# www/webassist 同理，路径为 $MAIN/modules/www/webassist
```

该改动位于子模块工作区内部，不受父仓库跟踪，不会进提交。不修也能提交父仓库的改动（`git status` 对子模块路径会报错但可忽略），修了则 `git status` 恢复干净。

## 提交时的坑

`git add` 没有 `--ignore-submodules` 选项。若 `git status` 因陷阱二报错，先把 `.git` 路径修好再 add，或 add 时只点名父仓库内的目标文件（如 `git add server/WebApi.cpp`），不要用 `git add -A`。

## 清理

编排方（父 agent）在全部合入后统一清理：

```sh
rm -rf .wt/ && git worktree prune
git branch -D <每个 ticket 分支>
```

`git worktree remove` 在子模块 `.git` 已损坏的树上可能失败，直接删目录再 `prune` 更省事。
