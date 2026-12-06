# Git remotes 与分支机制

Diátaxis：**reference**（含一次性 setup）。

从 `AGENTS.md` 在配置 remote、钩子、分支角色或 master 推送防线时打开。
硬门禁（只推 origin、分支角色、`MLK_RELEASE_PUSH`）仍在 `AGENTS.md`。

## 一次性初始化

`.git/config` 不随 clone 分发。新克隆后先跑：

```sh
tools/git-baseline/setup.sh
```

脚本写入：

| 配置 | 值 | 作用 |
| --- | --- | --- |
| `remote.upstream.pushurl` | `disabled://blocked` | upstream 在 remote 解析阶段就无法推送 |
| `remote.pushdefault` | `origin` | 裸 `git push` 只走自有仓库 |
| `branch.master.remote` | `origin` | master 的裸 `git pull` 只拉自己的 fork |
| `branch.master.pushRemote` | `disabled://blocked` | master 上的裸 `git push` 直接失败 |
| `core.hooksPath` | `githooks` | 让 pre-push 钩子随仓库分发 |

`githooks/pre-push` 在建立网络连接前拒绝非 `origin` 的推送，以及不符合分支与 tag 规则的 ref。

**为什么 pushurl 不能省。** `git push --no-verify` 会跳过钩子。只有 `disabled://blocked` 不可绕过。

**为什么不能写成裸字符串 `DISABLED`。** git 会把它当相对路径。若工作目录下存在同名仓库，推送会被静默放行。必须保留 `disabled://` 协议前缀。

## 分支角色（细则）

| 分支 | 角色 |
| --- | --- |
| `master` | 对外发布。只接受已验证分支的合并。不直接提交，不直接裸推 |
| `feature/develop` | 日常开发。直接提交、推送。推送时跑哪些 CI 见 `ci.md` |
| `feature/merge_upstream` | 基线合并验证场。只用于合入 `upstream/master` |

`branch.master.remote` 指向 `origin`，所以 master 上的裸 `git pull` 只同步自己的 fork，拉不到基线。

## master 推送的三层防线

| 层 | 机制 | 拦什么 | `--no-verify` 下 |
| --- | --- | --- | --- |
| 第一层 | `branch.master.pushRemote=disabled://blocked` | 裸 `git push` | 仍生效 |
| 第二层 | `githooks/pre-push` 检查 `refs/heads/master` | 显式 `git push origin master` | 失效 |
| 第三层 | GitHub 分支保护 | 任何机器上的任何推送 | 仍生效 |

只配第一层时，显式 `git push origin master` 仍成功；加上钩子后被拒。
`--no-verify` 击穿第一层的显式推送场景和第二层。第三层是唯一能兜住 `--no-verify` 的机制。

发版推 master 必须显式声明：

```sh
MLK_RELEASE_PUSH=1 git push origin master
```

`git -c branch.master.pushRemote=origin` 只绕过第一层，第二层照样拒绝。
