# 推送前

Diátaxis：**how-to**。

触发：向 `origin` 推送分支或 tag 之前。硬门禁见 `AGENTS.md`；CI 细节见 `ci.md`。

## 检查清单

1. 确认 `git remote -v` 里 `origin` 是你自己的仓库。
2. 推 `feature/develop` 时预期跑 `linux` 与 `linux_webrtc_sfu`（详见 `ci.md`）。全平台门禁在 PR 上。
3. 不要给 `docker.yml` / `docker_py.yml` 加回 `push` / `pull_request`。
4. 推 `master` 仅发版，且带 `MLK_RELEASE_PUSH=1`（见 `git-remotes.md`）。
5. 推 tag 前对照 `tag.md` 的命名规则。
