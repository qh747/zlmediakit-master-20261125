# 媒体服务相对 `upstream/master` 的改动台账

基线：`upstream/master` @ `a962ddef`（与当前 `feature/develop` merge-base 相同）。
范围：`src/`、`server/`、`webrtc/`、`conf/config.ini`、媒体面测试与 CI。
不含：`golang/webrtc_sfu/`、`www/webrtc_sfu/`、`tests/js/`。

口径：每条记「文件 / 改了什么 / 为什么 / 来源」。细节见对应 ADR 与 `.scratch` 票。

## 现行条目

### 新增

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcSfuTransport.h` / `.cpp` | SFU 会议 transport：整表座位绑定、源解析、转发 | 单 transport SFU 会议 | ADR-0001、ADR-0003；`.scratch/webrtc_sfu/issues/01` |
| `tests/test_webrtc_sfu.cpp` | 媒体面 SFU 单元测 | 锁座位绑定与解析行为 | `.scratch/webrtc_sfu/issues/11` |
| `tests/integration/test_webrtc_sfu.py` 等 | SFU / DTLS / 前端 / body limit 集成测 | 闸门与浏览器套件 | `.scratch/webrtc_sfu`、`webrtc_sfu_frontend` |
| `tests/integration/requirements.txt` | 集成测依赖 | 同上 | — |
| `.github/workflows/linux_webrtc_sfu.yml` | SFU CI workflow | 推 develop 跑 SFU 门禁 | `.scratch/webrtc_sfu/issues/09` |

### 修改（基线文件上的叠加）

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcTransport.cpp` / `.h` | 注册 `sfu`→`sfu_plugin`；`_ssrc_to_track_send` 在 protected；BYE 与上游一致 | 入会专用鉴权；子类 mid 查找；回基线 BYE | ADR-0001、ADR-0010 |
| `server/WebApi.cpp` | `type=sfu` 回 token；`/webrtc_sfu_bind`（`CHECK_SECRET`）、`/webrtc_sfu_info` | 入会可删、座位声明与排障；bind 用 secret | ADR-0010、ADR-0003；票 `02`/`04`/`10` |
| `server/WebHook.cpp`、`src/Common/config.h` / `.cpp`、`server/pyinvoker.*` | `kBroadcastSfuJoinAuth` / `on_sfu_join` | 入会闸门 | ADR-0010 |
| `conf/config.ini` | `on_sfu_join` 指向本机；`on_publish`/`on_server_keepalive` 空；`maxReqSize=131072` | 开箱对接信令；满员 offer | design §11；ADR-0010 |
| `src/Rtcp/RtcpContext.cpp` | `fraction lost` 移位优先级与饱和；负区间丢包按 0 | 修复伪丢包比例，质量条可读 | `.scratch/webrtc_sfu_ui_polish/issues/10` |
| `tests/CMakeLists.txt` | 挂入 `test_webrtc_sfu` | 编译 SFU 单测 | 票 `11` |
| `.github/workflows/*.yml`（除 docker 仅 dispatch 外） | 分支触发等与 fork 对齐 | CI 矩阵 / 最小权限 | 票 `09`；AGENTS.md |

### 不属于 SFU 会议主线、单独成节

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `src/Rtcp/RtcpContext.cpp` | 见上 | 质量条 / RFC 3550 实现正确性，服务前端质量指示，非入会鉴权 | ui_polish 票 `10` |
| `.github/workflows/docker.yml` / `docker_py.yml` | `on:` 收窄为 `workflow_dispatch` 等 | 避免 fork 误推官方 Docker Hub | AGENTS.md |

## 历史

（回退时在此留一行；现行表删对应条目。）

## 维护规则

1. 改 `upstream/master` 已有文件或新增媒体面文件时，同一次提交追加本台账。
2. 条目只写结论、理由与来源，不写代码细节。
3. 回退时删现行条目，并在「历史」留一行。
4. 硬决策仍写 ADR，台账链过去。
