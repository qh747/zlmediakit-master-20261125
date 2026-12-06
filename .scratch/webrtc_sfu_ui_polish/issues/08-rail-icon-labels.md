# 08: 悬停轨图标+文字（四个按钮）

**Status:** ready-for-agent

**What to build:** 视频窗格悬停轨上的禁麦、禁摄、录制、转让四个按钮改成「图标+文字」显示；文字是否显示受界面右上方「文字」按钮控制（同一 `data-labels` 机制）。

对使用者可见的效果：悬停轨按钮不再是一排纯文字，而是图标+文字胶囊；点「文字」开关后轨按钮文字与顶栏/底栏按钮文字一起显隐，且开关状态照旧记在 localStorage。

**已拍板：** 四个按钮一起改（含转让）；「停止录制」用方块停止符（录制=圆点、停止=方块，动作一一对应）。

- [ ] 构造点改 `svg + span.rail-text`：`railButton`、`railMuteButton`、转让按钮、`makeRecordButton`
- [ ] `setMediaRailLabel`（禁↔恢复唯一文案源）从 `textContent` 改 innerHTML+图标同翻：禁麦/禁摄用斜线关态图标，恢复麦/恢复摄用开态图标（复用 `client.js:3935-3945` 侧栏现成 SVG）
- [ ] `syncRecordingChrome`（录↔停唯一更新器）同翻：录制=新画圆点、停止=新画方块停止符
- [ ] 新画转让图标（风格沿 24×24 / stroke 1.8 / fill none）
- [ ] CSS：`.tile-rail` 按钮加 inline-flex/gap/图标尺寸（参照 `.meeting-btn` 338-351）；新增 `html[data-labels="off"] .tile-rail .rail-text { display:none }` 及按钮收窄
- [ ] `title`/`aria-label` 恒为全文，labels 关时读屏不受损
- [ ] 核对 `docs/tests/webrtc_sfu_host_record_manual.md` TC-08（labels 默认 on，仍成立）

**验收：** 四按钮图标+文字；文字开关即时生效并记忆；labels 关时图标可辨、悬停 title 可读；录制↔停止、禁↔恢复的图标随状态正确翻转。

## Comments
