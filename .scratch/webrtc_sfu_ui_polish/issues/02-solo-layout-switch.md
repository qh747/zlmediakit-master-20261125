# 02: 单人入会后可点击视频切换布局

**Status:** done

**What to build:** 单人入会（房间只有自己）时，点击视频画面能在网格/演讲两种布局间切换，且变化肉眼可辨；顶栏「网格/演讲」按钮组在单人时也显示。预选的 pin 保留到第二人加入时决定谁上大窗。

对使用者可见的效果：单人时点画面，窗格在「窗口化 16:9」与「全铺 cover」两种样子间来回；第二人加入后按预选结果决定大小窗。

**根因（现状核实）：** 点击在代码上**会**切换（`client.js` nextPinned 会把自己钉上主舞台），但 ① `renderViewSwitch` 在 `order.length <= 2` 时把按钮组整个藏掉（注释写明是刻意取舍）；② 单人 grid=16:9 letterbox 与 stage=cover 全铺几乎无差，且单人时名字胶囊也藏（`syncSoloNameVisibility`）→ 感知即「不生效」。

- [x] `renderViewSwitch` 阈值 `order.length <= 2` → `=== 2`：单人显示按钮组，两人 PiP 仍隐藏；双语注释改写记录新理由
- [x] `renderLayout` 在 order.length === 1 时给 `#grid` 标 `data-solo`（stage 视图下属性存在但选择器不命中，无害）
- [x] CSS `.grid[data-solo] > .tile` 限宽 72% 居中，单人网格读作「窗口化」，舞台读作「全铺」
- [x] 不动 `gridFor`/`relayoutGrid`（受测纯函数，多人路径零影响）
- [x] 检查过 tests/js：无钉住「≤2 隐藏按钮组」的断言，90/90 全过

**验收：** 单人点击画面两种布局切换且变化明显；按钮组单人可见、按下态与画面一致；第二人加入后大窗归属符合单人时预选的 pin。

## Comments

- 2026-12-06 反转：实测后判定「单人没有可切的对象」，本票的决策（单人显示按钮组 + 点击可切 + data-solo 窗口化）被 [票 06](06-solo-no-switch.md) 整体翻面——按钮组回到 ≤2 人隐藏，点击在单人时拦截，回到单人清 pin 归一成网格。spec.md 假设 1 一并作废。
