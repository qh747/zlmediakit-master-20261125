# RELEASE tag

Diátaxis：**how-to**（命名规则为 reference）。

触发：打或推 `RELEASE-V*` tag。历史特例、远端重命名、已知绕过见 `git-baseline.md`。
格式由 `githooks/pre-push` 强制校验。

## 命名

格式 `RELEASE-V<主>.<次>.<修>-<YYYYMMDD>`，示例 `RELEASE-V1.0.0-20261126`。

| 项 | 规则 |
| --- | --- |
| 正则 | `^RELEASE-V[1-9][0-9]*\.[0-9]+\.[0-9]+-[0-9]{8}$` |
| 大小写 | 全大写。`release-` 开头的会被拒 |
| 版本号 | 三段，不允许前导零（`V01.0.0` 拒绝），不允许缺段（`V1.0` 拒绝） |
| 日期 | 发版日，不是 commit 日期。必须是真实存在的日期 |
| 类型 | annotated。lightweight 的 `creatordate` 等于 commit 时间，写不出打标日 |

钩子用纯 shell 校验日期，不用 `date -d`（GNU 专有，macOS BSD date 会报错）。

## 创建

只在 `master` 上打，`-m` 里写所基于的基线 SHA：

```sh
git switch master
git tag -a RELEASE-V1.1.0-20261201 -m "基于 ZLMediaKit 基线 master <sha>"
git push origin RELEASE-V1.1.0-20261201
```

## 排序查询

默认排序是字典序，会把 `V1.10.0` 排到 `V1.2.0` 前面。查最新版本用：

```sh
git tag --list --sort=version:refname | grep '^RELEASE-V'
```

同一天第二版会撞名。升 PATCH，或显式 `-f` 并说明原因。更多例外见 `git-baseline.md`。
