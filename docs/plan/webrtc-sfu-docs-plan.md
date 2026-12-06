# WebRTC SFU 文档体系与维护规则规划

- 日期：2026-12-05
- 状态：待执行
- 范围：只新增/修改文档、规则与文档检查；不改业务代码，不做 git 提交

## 1. 背景与已核实事实

- `docs/webrtc_sfu/` 在规划时为空。
- 最新提交 `66ee7ac7 docs(webrtc_sfu): 移除执行过程文档` 删除了原来的
  `design.md`（1084 行）和 `fix-remove-seats-mutex.md`（194 行）。
  因此本次是**重新建立一套长期文档**，不是恢复旧文件。
- SRS 仓库内 `trunk/doc` 实际是扁平参考集：`README.md`、`Architecture.md`、
  `Features.md`、`PERFORMANCE.md`、`Resources.md`、`Dockers.md`、`CHANGELOG.md`。
  完整手册在官网，不在仓库。参考它的是“按读者组织”的思路，目录按本次要求改为子目录。
- 仓库已有领域文档：根目录 `GLOSSARY.md`，以及 `docs/adr/0001` 到 `0007`。
  新文档必须沿用这些术语；决策理由引用 ADR，不重复论证。

## 2. 目标

1. 增加规则约束：后续 agent 完成 WebRTC SFU 相关功能实现后，必须同步更新
   `docs/webrtc_sfu/` 下的文档，并在根索引登记新增/删除的文档。
2. 基于当前实现建立一套可长期维护的 SFU 文档，按子目录组织，覆盖架构、功能、
   协议、媒体面接口、部署、运维、测试、内部实现和前端。

## 3. 最终目录结构

```
docs/webrtc_sfu/
├── README.md
├── overview/
│   ├── architecture.md
│   ├── features.md
│   └── resources.md
├── reference/
│   ├── signaling-protocol.md
│   └── media-plane-api.md
├── guides/
│   ├── deployment.md
│   ├── operations.md
│   └── testing.md
└── internals/
    ├── media-plane.md
    ├── signaling-service.md
    └── frontend.md
```

约定：

- 子目录不带序号，阅读顺序由根 `README.md` 控制。
- 只保留根 `README.md` 统一索引，子目录不放局部 README。
- 文件名与子目录名统一 kebab-case 英文；内容中文，术语与 API 标识保留英文。
- 不新增 `changelog.md`：git 历史就是变更记录。
- 不新增 `performance.md`：目前没有基准数据，容量与限制并入
  `guides/operations.md`，有实测数据后再拆。

## 4. 各文档范围

| 文件 | 范围 |
| --- | --- |
| `README.md` | 总索引、快速开始（编译/配置/启动/验证）、文档维护入口 |
| `overview/architecture.md` | 目标与非目标、组件图、信令面/媒体面边界、入会/离开/换人/takeover 时序、并发与生命周期 |
| `overview/features.md` | 功能清单与明确非目标 |
| `overview/resources.md` | 已有 ADR、`GLOSSARY.md`、源码入口、外部标准链接 |
| `reference/signaling-protocol.md` | WebSocket 方法、信封、错误码、Layout、`seat_update`、ping/超时、鉴权顺序 |
| `reference/media-plane-api.md` | `/index/api/webrtc?type=sfu`、`webrtc_sfu_bind`、`webrtc_sfu_info`、`delete_webrtc`、三个 hook |
| `guides/deployment.md` | 编译、`sigConf.ini`、`conf/config.ini` 三个 hook 与 `maxReqSize`、启动、验证、部署拓扑 |
| `guides/operations.md` | 日志、排障、常见故障、容量与限制（含 SDP 大小、outbox） |
| `guides/testing.md` | C++/Go 单测、E2E、Python 集成、`linux_webrtc_sfu` CI、本地运行、覆盖盲区 |
| `internals/media-plane.md` | C++ `WebRtcSfuTransport`、座位绑定、datachannel relay、`RtpSwitchCorrector` |
| `internals/signaling-service.md` | Go 包分层、join/leave/takeover 事务、锁序、`outbox` |
| `internals/frontend.md` | `www/webrtc_sfu/` 的渲染、媒体控制、聊天实现 |

旧 `design.md` 的内容拆分去向：

| 旧内容 | 新位置 |
| --- | --- |
| §1 目标、§4 架构、§5 时序、§7.1-7.2 新增文件/夹点、§8.1-8.2 模块/并发 | `overview/architecture.md` |
| §5.3 报文、§6.1 Layout、§6.2 `seat_update`、§6.3 错误码、§8.3 上限/口令 | `reference/signaling-protocol.md` |
| §6.4 三个接口、§6.5 三个 hook、§7.4 绑定语义 | `reference/media-plane-api.md` |
| §7.3-7.7 C++ 实现 | `internals/media-plane.md` |
| §8 Go 内部 | `internals/signaling-service.md` |
| §9 前端 | `internals/frontend.md` |
| §6.4 配置、§6.5 hook、§10 部署/安全 | `guides/deployment.md` |
| §7.7 已知缺陷、§9.2-9.4 前端陷阱、容量/限制 | `guides/operations.md` |

## 5. 规则落盘

### 5.1 `AGENTS.md`

在 `## Agent skills` 之后新增：

```markdown
## Documentation

`docs/webrtc_sfu/` 是 SFU 会议的长期文档入口。凡改动涉及
`webrtc/**`、`golang/webrtc_sfu/**`、`www/webrtc_sfu/**`、`server/WebApi.*`
的 SFU 端点、`conf/config.ini` 的 SFU hook/`maxReqSize`、`tests/**` 的 SFU 测试
或 `.github/workflows/linux_webrtc_sfu.yml`，必须在同一次改动中更新受影响文档，
并在 `docs/webrtc_sfu/README.md` 索引中登记新增/删除的文档。

改动类型到文档的映射、术语与 ADR 的更新规则见 `docs/agents/docs.md`。
纯文档改动不触发本条；不改变外部行为且不改变 `internals/` 文件/函数地图的
内部重构，也不触发。
```

### 5.2 新建 `docs/agents/docs.md`

```markdown
# Docs: webrtc_sfu

`docs/webrtc_sfu/` 是 SFU 会议的长期文档。本文件规定什么改动必须更新哪些文档。

## 触发范围

- `webrtc/**`
- `golang/webrtc_sfu/**`
- `www/webrtc_sfu/**`
- `server/WebApi.cpp` / `server/WebApi.h` 的 SFU 端点
- `conf/config.ini` 的 SFU hook、`maxReqSize`
- `tests/**` 的 SFU 测试
- `.github/workflows/linux_webrtc_sfu.yml`
- 以及任何会改变上述文档所述行为的改动

## 改动类型 → 必更文档

| 改动 | 文档 |
| --- | --- |
| WebSocket 方法、错误码、Layout、seat_update | `reference/signaling-protocol.md` |
| ZLM HTTP 接口、三个 hook | `reference/media-plane-api.md` |
| 编译、配置项、部署拓扑、启动 | `guides/deployment.md` |
| 用户可见行为、边界、非目标 | `overview/features.md` |
| 组件、时序、并发、生命周期 | `overview/architecture.md` |
| C++ 媒体面内部结构 | `internals/media-plane.md` |
| Go 信令服务内部结构 | `internals/signaling-service.md` |
| 前端渲染、媒体控制、聊天 | `internals/frontend.md` |
| 测试、CI、本地运行 | `guides/testing.md` |
| 日志、排障、容量、限制 | `guides/operations.md` |
| 新增/删除文档 | `README.md` 索引 |

## 术语与决策

- 术语变化或新增术语：更新根目录 `GLOSSARY.md`。
- 难以逆转、且未来读者会问“为什么”的决策：新增 `docs/adr/`，
  不要在文档里重复论证。

## 完成前

- 相对链接全部有效。
- 每篇 `docs/webrtc_sfu/**/*.md`（根 README 除外）都在 `README.md` 索引里。
- `tools/docs/check-links.py` 通过。
```

## 6. 机械检查

新增 `tools/docs/check-links.py`：

- 递归扫描 `docs/webrtc_sfu/**/*.md`，检查相对链接目标存在。
- 检查根 `README.md` 索引覆盖除自身外的全部文档。
- 忽略外部 URL、页内锚点和代码块内的示例链接。
- 退出码非 0 即失败。

新增 `.github/workflows/docs.yml`：

- 只在 `docs/**`、`AGENTS.md`、`docs/agents/**` 改动时触发。
- 只运行上述检查，不跑 C++ 构建。
- `permissions: contents: read`。

## 7. 执行顺序

1. 先核对当前实现，再写 12 篇文档。内容以当前代码为准，引用标注 `文件:行号`。
2. 落 `AGENTS.md` 规则与 `docs/agents/docs.md`。
3. 加 `tools/docs/check-links.py` 与 `.github/workflows/docs.yml`。
4. 跑一遍链接检查，确认根索引覆盖全部文档。
5. 自查：没有改业务代码，没有 git 提交。

## 8. 边界与非目标

- 不恢复旧 `design.md`；耐久内容拆分进新文档，决策理由只引用已有 ADR。
- 不新增 `changelog.md`、`performance.md`。
- 不在文档里复制 ADR 的论证过程。
- 不引入文档站点生成器，不做静态站点。
- 不修改 `webrtc/`、`golang/webrtc_sfu/`、`www/webrtc_sfu/` 等业务代码。

## 9. 执行前注意：规划期间已有新功能点开发

本次规划基于规划开始时的代码快照。规划期间 WebRTC SFU 功能**已有新的功能点开发**，
执行本规划时必须先处理这个时间差：

1. **先重新核对当前实现**：执行前先看当前分支 HEAD、工作区改动和最近提交，
   不要直接照搬规划里提到的旧文件、旧接口、旧错误码或旧行为。
2. **以当前代码为准**：如果规划描述与当前实现冲突，以当前实现为准，并在文档里
   写当前行为；不要为了贴合旧规划而写已经失效的结论。
3. **新功能点要补进对应文档**：按第 4 节的范围判断落在
   `overview/features.md`、`overview/architecture.md`、`reference/*`、
   `internals/*`、`guides/*` 的哪一篇，不能只更新 README。
4. **检查旧结论是否失效**：重点核对 WebSocket 方法、错误码、Layout/m-line 规则、
   ZLM 接口与 hook、配置项、前端交互、测试与 CI。任何一项变化都要同步。
5. **新术语与新决策**：新功能引入新术语时更新 `GLOSSARY.md`；引入难以逆转的
   决策时新增 ADR，再在文档里引用。
6. **规划本身可修订**：如果新功能让某个文档的拆分不再合理，可以在执行时调整
   目录或合并文档，但要同步更新 `docs/agents/docs.md` 的映射表和检查脚本。

一句话：执行时把本规划当方向，不当事实来源；事实来源永远是当前代码。

## 10. 验收清单

- [ ] `docs/webrtc_sfu/` 下 12 篇文档齐全，目录结构与第 3 节一致。
- [ ] 根 `README.md` 索引覆盖全部文档。
- [ ] 文档内容与当前实现一致，关键结论有 `文件:行号` 依据。
- [ ] 规划期间的新功能点已写入对应文档。
- [ ] `AGENTS.md` 已新增 `## Documentation`。
- [ ] `docs/agents/docs.md` 已创建，映射表路径与最终目录一致。
- [ ] `tools/docs/check-links.py` 与 `.github/workflows/docs.yml` 已创建。
- [ ] 链接检查通过。
- [ ] 未修改业务代码，未执行 git 提交。
