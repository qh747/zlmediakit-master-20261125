# 07: 动态布局与 pin

**Status:** done

**What to build:** 窗格按人数自动排布，以及点选放大。

对使用者可见的效果：人数变化时窗格自动重排；点任意小窗把它放大成主舞台、其余缩成底部胶片条；再点
主舞台还原；点胶片条里的另一个窗格换大窗。

Blueprint：[prototype-notes.md](../prototype-notes.md) 的 A 变体。注意胶片条不是常驻元素 —— 未 pin
时是纯网格。

**Blocked by:** 05

- [x] 列数规则：1 人 1 列、2 人 2 列、3–4 人 2 列、5–6 人 3 列、7 人以上 3 列
- [x] 行数由人数与列数推出，窗格等分可用空间，不溢出、不滚动
- [x] 人数变化时重排，不重新入会、不重新协商
- [x] 未 pin 时是全屏网格，不存在胶片条
- [x] 点小窗进入 pin：该窗格占主舞台，其余进入底部胶片条
- [x] pin 状态下点主舞台还原为网格
- [x] pin 状态下点胶片条中的另一个窗格，主舞台换成它，其余仍留在胶片条
- [x] pin 状态为纯本地状态，不发送任何报文
- [x] 被 pin 的人离开时自动还原为网格，不留空主舞台
- [x] 布局数学（列数规则与 pin 映射）是纯函数，可在无浏览器环境单测
- [x] 纯函数单测覆盖：各人数下的列数与行数、三种点击的映射、被 pin 者离开后的映射
- [x] 接缝断言：三种点击各产生预期的主舞台与胶片条成员
- [x] 接缝断言：pin 期间协商次数不增长
- [x] 窗口尺寸变化时窗格不塌陷（每一层父级都有确定高度）

## 实现

布局数学拆到 `www/webrtc_sfu/layout.js`（UMD：浏览器当普通 `<script>`，Node 直接 `require`），
导出 `columnsFor`、`rowsFor`、`gridFor`、`nextPinned`、`viewFor`。`client.js` 只剩「把
`viewFor` 的结果写成 DOM」。`index.html` 加了 `#stage-view`（内含 `#stage` 与 `#strip`），默认
隐藏，所以未 pin 时不存在胶片条。

单测在 `tests/js/layout.test.js`，14 条，`node tests/js/layout.test.js` 即可跑，零依赖
（`node:test` + `node:assert`）。

## 踩到的坑

**1. 布局数学不能留在 `client.js`。** 那个文件一加载就 `getElementById`、读 `location.protocol`，
Node 里 require 不了。不拆出来「无浏览器单测」这条要求就没法满足。

**2. pin 必须移动元素，不能重建。** 用 `appendChild` 把窗格从网格搬进主舞台：从文档摘下再插回，
`<video>` 的 `srcObject` 与播放位置都保留（HTML 规范，只有 `load()` 会重置）。换成 `cloneNode`
后**所有其他 pin 断言照样通过**——反向验证时确认过。原因是重建只丢了 `srcObject`，而 pin 相关
的断言都在查「谁在主舞台、谁在胶片条」。所以专门加了一条「元素与流同一性」的断言。真实影响是
被 pin 的人一直黑屏：`ontrack` 对已协商的 transceiver 不会再触发。

**3. 可见窗格不能只扫 `grid.children`。** pin 之后窗格被搬进主舞台与胶片条，网格是空的。第一版
就是这样，`renderLayout` 第二次调用会看到 0 个可见窗格。改成从 `session.tiles` 加本地预览取身份。

**4. `renderLocalTile` 也不能只查 `grid`。** pin 时本地窗格可能躺在主舞台或胶片条里，`grid`
里查不到就当成「没有」，于是新建一个并插进隐藏的网格，屏幕上少一个窗格。改成文档级查找，并在
**原父容器里**原位替换。

**5. 「被 pin 者离开」不需要分支。** 它落在 `viewFor`：pinned 身份不在可见集合里就等于没 pin。
所以删窗格与重置 pin 是同一件事，不会出现空主舞台。

**6. 网格高度链。** `#stage-view` 与 `#stage` 都要 `min-height: 0`，否则 `grid-template-rows`
的 `1fr` 算不出确定高度，窗格塌成 0 高——原型的 C 变体正是这样塌的。断言在 1280×720 与
640×480 两种窗口下查三者高度都不为 0。

## 测试钩子

`window.__sfuTestView()` 返回 `order`、`pinned`、`gridHidden`、`stageViewHidden`、
`stageIDs`、`stripIDs`、`gridIDs`、`columns`、`rows`。断言读这个而不是数 DOM：数 DOM 会依赖
元素顺序，而顺序是实现细节。

`window.__sfuTestClickTile(id)` 走真实的点击路径（事件委托），不是直接调 `renderLayout`，
所以断言覆盖的是「点了之后会怎样」。

`seed_seats` 先 `__sfuTestDisconnect()` 再造窗格：服务端会持续推自己的 `seat_update`，在造表与
断言之间落一帧就会把伪造的座位表换回真实的（近乎空）房间。实测：不先断连，pin 断言在下一次往返
后就失败。

## 反向验证

- 3 人改成 3 列 → 两条列数/几何单测失败
- 去掉「点主舞台还原」 → 对应单测失败
- 让被 pin 者离开后仍 pin → 两条单测失败
- pin 时胶片条只放第一个人 → 两条浏览器断言失败
- pin 时 `cloneNode` 重建 → 「元素与流同一性」断言失败（`videoMarker: None`）

14 条单测 + 25 条浏览器断言，浏览器套件连跑三次全过。
