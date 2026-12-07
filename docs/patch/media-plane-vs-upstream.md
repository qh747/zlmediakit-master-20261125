# 媒体服务相对 `upstream/master` 的改动台账

基线：`upstream/master` @ `44c2b033`（与当前 `feature/develop` merge-base 相同）。
范围：`src/`、`server/`、`webrtc/`、`conf/config.ini`、媒体面测试与 CI。
不含：`golang/webrtc_sfu/`、`www/webrtc_sfu/`、`tests/js/`。

口径：每条记「文件 / 改了什么 / 为什么 / 来源」。细节见对应 ADR（本地票不进仓，台账不链 `.scratch`）。

## 现行条目

### 新增

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcSfuTransport.h` / `.cpp` | SFU 会议 transport：整表座位绑定、源解析、转发 | 单 transport SFU 会议 | ADR-0001、ADR-0003 |
| `tests/test_webrtc_sfu.cpp` | 媒体面 SFU 单元测 | 锁座位绑定与解析行为 | ADR-0003 |
| `tests/integration/test_webrtc_sfu.py` 等 | SFU / DTLS / 前端 / body limit 集成测 | 闸门与浏览器套件 | ADR-0001 |
| `tests/integration/requirements.txt` | 集成测依赖 | 同上 | — |

### 修改（基线文件上的叠加）

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcTransport.cpp` / `.h` | 注册 `sfu`→`sfu_plugin`；`_ssrc_to_track_send` 在 protected；BYE 与上游一致 | 入会专用鉴权；子类 mid 查找；回基线 BYE | ADR-0001、ADR-0010 |
| `server/WebApi.cpp` | `type=sfu` 回 token；`/webrtc_sfu_bind`（`CHECK_SECRET`）、`/webrtc_sfu_info` | 入会可删、座位声明与排障；bind 用 secret | ADR-0010、ADR-0003 |
| `server/WebHook.cpp`、`src/Common/config.h` / `.cpp`、`server/pyinvoker.*` | `kBroadcastSfuJoinAuth` / `on_sfu_join` | 入会闸门 | ADR-0010 |
| `conf/config.ini` | `on_sfu_join` 指向本机；`on_publish`/`on_server_keepalive` 空；`maxReqSize=131072` | 开箱对接信令；满员 offer | ADR-0010 |
| `tests/CMakeLists.txt` | 挂入 `test_webrtc_sfu` | 编译 SFU 单测 | ADR-0003 |

### 不属于 SFU 会议主线、单独成节

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `.github/workflows/docker.yml` / `docker_py.yml` | `on:` 收窄为 `workflow_dispatch` 等 | 避免 fork 误推官方 Docker Hub | AGENTS.md |

## 历史

| 日期 | 文件 | 说明 |
| --- | --- | --- |
| 2026-12-07 | `src/Rtcp/RtcpContext.cpp` | 撤销自研 fractionLost 修复（移位优先级、255 饱和、负区间按 0），改用 upstream `1f43ec3d`（#4887）。上游覆盖更全：签名累计丢包、RR 独立基线 `_rr_last_expected` / `_rr_last_lost`（`getLossRate()` 不再污染 RR 统计窗口）、`_packets` 归零守卫 |
| 2026-12-07 | `.github/workflows/android.yml` 等 8 个平台 workflow | 触发条件回退基线 `[push, pull_request]`：fork 不再让 develop 只跑 `linux`，tag 推送也会触发平台构建 |
| 2026-12-07 | `.github/workflows/linux_webrtc_sfu.yml`、`docs.yml` | 删除自建 workflow。SFU 的 Go 测试、Python 集成（真实 DTLS / 座位绑定 API / `maxReqSize`）、浏览器套件与文档相对链接检查不再有 CI 门禁，只能本地跑；C++ 单测 `test_webrtc_sfu` 仍随 `linux.yml` 的 `ctest` 运行 |

## 维护规则

1. 改 `upstream/master` 已有文件或新增媒体面文件时，同一次提交追加本台账。
2. 条目只写结论、理由与来源，不写代码细节。
3. 回退时删现行条目，并在「历史」留一行。
4. 硬决策仍写 ADR，台账链过去。
