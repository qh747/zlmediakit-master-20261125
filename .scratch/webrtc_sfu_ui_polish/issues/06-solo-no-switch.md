# 06: 单人禁切换（反转票 02）

**Status:** done

**What to build:** 会议中只有 1 人时彻底禁止网格/演讲切换：顶栏「网格/演讲」按钮组隐藏，点击视频窗格也不切换。回到单人时画面归一成网格。

对使用者可见的效果：单人房间里无论怎么点画面，布局都是一块居中 16:9 窗格；两人及以上一切照旧（PiP 互切、按钮组显示）。

**反转的既有决策：** 票 02（done）选了「单人显示按钮组 + 点击可切 + data-solo 窗口化样式」。实测后翻面：单人没有可切的对象，保留切换只会让人疑惑。spec.md 假设 1 一并翻面。

- [x] 撤 `renderViewSwitch` 阈值 `order.length === 2` → `<= 2`，双语注释改写（含票 06 翻面出处）
- [x] 撤 `renderLayout` 的 data-solo 标记段与 `style.css` 的 `.grid[data-solo] > .tile` 规则块（grep 全仓无残留）
- [x] 增点击拦截：click 委托处理器在 `visibleTiles()` 之后 `if (visible.length === 1) return;`
- [x] 增单人归一：`renderLayout` 在 viewFor 之前 `order.length === 1` 时 `session.pinned = null`
- [x] 不动两人 PiP 互切分支与 `syncSoloNameVisibility`
- [x] 票 02 文件尾记反转备注
- [x] `tests/integration/test_web_frontend.py` 新增 `test_solo_click_never_switches`（单人点击 view 不变 + 按钮组隐藏 + 第三人加入后按钮组回来）并注册进用例表

**验收：** 单人入会按钮组不可见、点画面 `__sfuTestView` 不变、窗格仍 letterbox 满宽；两人时点窗格互切照旧。

## Comments
