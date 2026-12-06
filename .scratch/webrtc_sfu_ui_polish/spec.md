# webrtc_sfu_ui_polish：SFU 前端界面调整（7 项 + 第二轮 4 项）

实际使用后收到 7 条界面调整需求，按耦合拆成 5 张票：

| 票 | 覆盖需求 |
| --- | --- |
| [01](issues/01-participants-spacing-and-sidebar-resize.md) | ①参会者行三图标间距调大 ⑦侧栏拖拽加宽 |
| [02](issues/02-solo-layout-switch.md) | ②单人入会后可点击视频切换布局 |
| [03](issues/03-record-tray-title.md) | ③录制预览小窗标题改短 |
| [04](issues/04-self-quality-bars.md) | ④参会者列表里自己的信号质量有真实统计 |
| [05](issues/05-host-mute-restore-toggle.md) | ⑤Host 在自己窗格可禁用自己 ⑥禁用↔恢复 toggle + `host_unmute` 信令 |

## 已拍板的假设（计划评审通过，改语义先改这里）

1. ~~第 ② 项是**修复为可切换**：单人点击视频可切换网格/演讲且变化肉眼可辨，预选的 pin 保留到第二人加入。~~ **已被第二轮推翻**（2026-12-06）：单人改为禁切换（票 06），见下方「第二轮」。
2. 第 ③ 项标题只标归属者：「user1 的录像」。
3. 第 ⑤ 项「禁用自己」＝本端开关（与底栏静音/关摄同一状态），不新增自指 `host_mute`。
4. 第 ⑥ 项「恢复」判据＝目标当前处于关着状态（不区分谁关的，Host 对座位媒体双向控制）；恢复后对端自动重新打开推流。
5. 第 ① 项间距 2px→8px。
6. 第 ⑦ 项列表/聊天共享同一栏宽；拖宽持久化；≤900px 抽屉态不拖拽。

## 与既有决策的关系

- 票 01 修订 [ADR 0007](../../docs/adr/0007-side-column-and-adaptive-grid.md)（及前端票 11）的「常驻栏永久占 320px」取舍 → 新增 ADR 0009。
- 票 05 的「禁止」概念补进 [GLOSSARY.md](../../GLOSSARY.md)（现有 **禁用** 是"控件背后没有设备"，**关掉** 是"自己关"，都不是它）。
- 票 03 同步改 [手测文档 TC-14](../../docs/tests/webrtc_sfu_host_record_manual.md) 钉住的旧文案。

## 第二轮（2026-12-06，实测反馈 4 项 + 1 张顺手 C++ 票）

实测后收到 4 条调整，立票 06-09；探索中发现的 C++ 统计 bug 顺手立票 10。

| 票 | 覆盖需求 |
| --- | --- |
| [06](issues/06-solo-no-switch.md) | ①只有 1 人时禁止网格/演讲切换（反转票 02） |
| [07](issues/07-self-quality-live-fix.md) | ②自己信号格实测仍灰（返工票 04：根因=HTTP 缓存头号嫌疑 + stats 匹配脆弱，非「没实现」） |
| [08](issues/08-rail-icon-labels.md) | ③禁麦/禁摄/录制/转让改图标+文字，文字随「文字」按钮显隐 |
| [09](issues/09-remove-chat-close.md) | ④删聊天面板的关闭按钮 |
| [10](issues/10-rtcp-fraction-precedence.md) | 顺手修 `RtcpContext.cpp` fractionLost 优先级 bug（C++） |
| [11](issues/11-test-suite-latent-debt.md) | 评审补立：集成套件三处潜伏红债返修（4da5100c 事后归档） |

第二轮六项已确认裁决：回到单人归一回网格；续用本目录编号；第 2 条修「加固匹配+杀缓存+产物卫生」三件套；停止图标用方块停止符；验证只跑单测、不重启运行中的 sfu 进程（Go 重启留给用户）；fractionLost bug 本轮加票修掉。票 11 为收尾评审补立，非用户实测需求。
