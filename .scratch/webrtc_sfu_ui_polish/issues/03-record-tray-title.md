# 03: 录制预览小窗标题改短

**Status:** done

**What to build:** 录制结束后的预览托盘标题不再显示「这是 user1 的一路上行录像，不是混好的会议室画面。」这样的解释长句，改为只标归属者：「user1 的录像」。

对使用者可见的效果：托盘标题一行短文案，归属者一眼可见，无科普式长句。

- [x] `client.js` `showRecordTray` 里的标题拼接改为 `who + ' 的录像'`（`who` 沿用 `'该成员'` 兜底）
- [x] 同步改 `docs/tests/webrtc_sfu_host_record_manual.md` TC-14 钉住的旧文案期望
- [x] Go 侧不动（recordFileNote 结构不变）

**验收：** Host 停录后托盘标题为「bob 的录像」样式，无「不是混好的会议室画面」字样；播放、下载行为不变。

## Comments

- code-review（规格轴）：TC-14 期望文案「bob 的录像。」多了句号，界面文案无句号，照字面验收会踩空。已改为「bob 的录像」。
