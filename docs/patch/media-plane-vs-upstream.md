# 媒体服务相对 `upstream/master` 的改动台账

基线：`upstream/master` @ `44c2b033`（与当前 `feature/develop` merge-base 相同）。
范围：`src/`、`server/`、`webrtc/`、`conf/config.ini`、媒体面测试与 CI。
不含：`golang/webrtc_sfu/`、`www/webrtc_sfu/`、`tests/js/`。

口径：每条记「文件 / 改了什么 / 为什么 / 来源」。细节见对应 ADR（本地票不进仓，台账不链 `.scratch`）。

## 现行条目

### 新增

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcSfuTransport.h` / `.cpp` | SFU 会议 transport：整表座位绑定、源解析、转发（下行批末 flush 对齐 Talk/Player，计在类型过滤之前；对账按 tuple+schema 认源，兄弟源注销不拆 reader；DTLS 完成后先 onShutdown 再 CHECK 拒绝 simulcast answer，避免套接字关掉后传输仍收多层 RTP；关流时上行源只在本传输 poller 上置空，避免与收包线程的数据竞争） | 单 transport SFU 会议 | ADR-0001、ADR-0003 |
| `tests/test_webrtc_sfu.cpp` | 媒体面 SFU 单元测 | 锁座位绑定与解析行为 | ADR-0003 |
| `tests/integration/test_webrtc_sfu.py` 等 | SFU / DTLS / 前端 / body limit 集成测。DTLS `close_stream` 等待媒体注册时让出事件循环，demux 下纯音频上行才能喂满 `wait_track_ready_ms` 并注册 | 闸门与浏览器套件；demux 套件不再被阻塞轮询卡死 | ADR-0001 |
| `tests/integration/requirements.txt` | 集成测依赖 | 同上 | — |

### 修改（基线文件上的叠加）

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `webrtc/WebRtcTransport.cpp` / `.h` | 注册 `sfu`→`sfu_plugin`；`_ssrc_to_track_send` 在 protected；BYE 与上游一致 | 入会专用鉴权；子类 mid 查找；回基线 BYE | ADR-0001、ADR-0010 |
| `src/Common/MultiMediaSourceMuxer.cpp` | `close` 先握住自身再回调推流端 | directProxy=0 时被关的是兄弟源，回调放下 Imp 会在 `close` 返回前析构 muxer，SFU 传输留在管理器里 | 解复用关闭链路 |
| `server/WebApi.cpp` | `type=sfu` 回 token；`/webrtc_sfu_bind`（`CHECK_SECRET`）、`/webrtc_sfu_info`（`id` + per-transport token，不认 secret） | 入会可删、座位声明；info 面向持 token 的成员自查与测试 | ADR-0010、ADR-0003 |
| `server/WebHook.cpp`、`src/Common/config.h` / `.cpp`、`server/pyinvoker.*` | `kBroadcastSfuJoinAuth` / `on_sfu_join` | 入会闸门 | ADR-0010 |
| `conf/config.ini` | `maxReqSize=131072` | 满员 offer | ADR-0010 |
| `conf/config.ini` | `on_stream_changed`、`on_server_started`、`on_sfu_join` 的注释指向会议部署文档（值留空） | 与基线一样不指向本机 8080；会议照文档必配 | ADR-0010 |
| `tests/CMakeLists.txt` | 挂入 `test_webrtc_sfu` | 编译 SFU 单测 | ADR-0003 |

### 不属于 SFU 会议主线、单独成节

| 文件 | 改了什么 | 为什么 | 来源 |
|---|---|---|---|
| `.github/workflows/docker.yml` / `docker_py.yml` | `on:` 收窄为 `workflow_dispatch` 等 | 避免 fork 误推官方 Docker Hub | AGENTS.md |

## 维护规则

1. 改 `upstream/master` 已有文件或新增媒体面文件时，同一次提交追加本台账。
2. 条目只写结论、理由与来源，不写代码细节。
3. 回退时删掉对应现行条目，不留历史记录。
4. 硬决策仍写 ADR，台账链过去。
