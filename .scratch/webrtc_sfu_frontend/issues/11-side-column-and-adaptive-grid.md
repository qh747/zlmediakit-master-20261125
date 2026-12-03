# 11: 右侧常驻栏与自适应窗格网格

**Status:** done

**What to build:** 会议屏改成「左侧自适应窗格网格 + 右侧常驻栏（参会者 / 聊天两个 tab）」，并把窗格皮肤换成悬浮卡。

对使用者可见的效果：视频画面在左边按容器宽高自动重排，每格保持 16:9 不裁切；右边常驻一条 320px 的窄栏，
上面是参会者列表（名字、谁静音了、网络质量、本地那个标「你」），下面是与它并排的聊天面板；点画面里
的某个人，他被放大到大窗，其余人排成一行小窗在下方；再点大窗回到网格；窗口窄于 900px 时侧栏收成
从右侧滑出的抽屉，画面拿回全宽。

Blueprint：[prototype-notes.md](../prototype-notes.md) 的 B 变体 + 皮肤 1。

**Blocked by:** 07, 08

- [x] 窗格区宽度随侧栏是否常驻而变：常驻时是视口减 320px，抽屉时是全宽
- [x] 列数由容器宽高与人数算出，不再写死 1/2/3；窄容器列数变少
- [x] 窗格保持 16:9，画面不裁切
- [x] 窗格按几何重排，总高度不超过窗格区，不出现纵向滚动
- [x] 人数变化时重排，不重新入会、不重新协商
- [x] 侧栏常驻 320px，含「参会者」「聊天」两个 tab
- [x] 参会者列表显示名字、麦克风状态、网络质量；本地那个标「你」
- [x] 不显示「主持」与「共享屏幕」——模型里没有这两个概念，不引入假信息
- [x] 点画面里的某个人进演讲模式：他占大窗，其余人排一行小窗在下方
- [x] 演讲模式下点小窗换大窗；点大窗回到网格
- [x] 两个人时仍是角落可拖动的小窗（PiP），点谁换谁
- [x] 窄于 900px 时侧栏变成从右侧滑出的抽屉，画面拿回全宽
- [x] 聊天面板搬进侧栏成为「聊天」tab，不再是浮层
- [x] 未读红点两处都有：坞里的聊天按钮与侧栏的聊天 tab
- [x] 页面标题前缀规则不变（未读时「● 房间名 - 会议」，不带计数）
- [x] pin 仍是纯本地状态，不发送任何报文
- [x] 窗格元素与 `srcObject` 不被重建（pin 用移动而不是克隆）
- [x] 窗口尺寸变化时窗格不塌陷（每一层父级都有确定高度）
- [x] 点参会者列表里的一行不会切换主舞台
- [x] 纯函数单测覆盖：容器驱动的列数与几何、tab 模型的未读转移
- [x] 接缝断言：三种点击各自产生预期的大窗与底部小窗成员
- [x] 接缝断言：pin 期间协商次数不增长

## 与已有票的关系

- **票 07** 的列数规则（「1 人 1 列、2 人 2 列、3–4 人 2 列、5–6 人 3 列、7 人以上 3 列」）被本票
  推翻。那张表把「9 人 → 3 列」写死了，但 9 人排 3 列是容器尺寸算出来的结论，不是人数决定的：
  加上 320px 常驻侧栏之后窗格区变窄，同一串人数在不同宽度下最合适的列数并不相同。
  列数规则改为按容器宽高算，纯函数部分跟着改。
- **票 07** 的其余不变量全部保留：布局数学仍是纯函数、仍可在无浏览器环境单测；pin 仍是纯本地
  状态；pin 是移动元素不是重建；「被 pin 者离开自动还原」仍落在 `viewFor` 里，不需要分支。
- **票 08** 的未读状态机保留四字段五迁移的骨架，但 `open`（`'closed'` / `'open'`）换成 `tab`
  （`'people'` / `'chat'`）：聊天搬进侧栏成为 tab 之后，「聊天是不是开着」与「侧栏选中哪个面板」
  是同一件事。
- **票 08** 的「面板用 transform 滑出而不是 hidden」不再成立。理由是「关着时它不占宽度，
  9 人房里永久牺牲 340px 会让每格更小」——本票选的正是永久牺牲 320px 的那条路。

## 不动的东西

协议一行不改。`join_accept.layout.mids` 与 `seat_update` 的结构照旧（design.md §6.1 / §6.2）；
下行窗格仍由 `seat_update` 驱动、仍以 `seat_id` 为键（design.md §9.2）；整场会议
`__sfuNegotiationCount` 保持为 1（ADR 0001）。ADR 0005 约束的是 SDP 的 m= 清单，与窗格在屏幕上
怎么排无关，不受影响。

## 术语

- **Tile（窗格）**：屏幕上代表一个 Seat 那个单元。原型那几轮里它叫「磁贴」，代码与票面叫
  「窗格」，两者混用是真实的歧义源。`GLOSSARY.md` 里定下 **Tile** 为准，「磁贴」列为要避开的
  说法；本次改动把代码与文档统一到「窗格」。
- **Sidebar（侧栏）**：会议屏右侧的常驻 320px 窄栏，内含参会者与聊天两个面板。
- **Pinned（钉住）**：被放大到大窗的 Member。纯本地 UI 状态，不进协议。

## 实现

**`www/webrtc_sfu/index.html`** — 会议屏改成 `.meeting-stage`（flex row）里放两块：左边
`.meeting-canvas`（窗格区 + 坞 + 提示条），右边 `#sidebar`（320px 常驻栏，含「参会者」「聊天」
两个 tab）。四个容器 id `#grid` / `#stage-view` / `#stage` / `#strip` **一个没改**：client.js 在模块
加载时抓的就是它们，浏览器接缝用例也按 id 找窗格。改结构不改 id。顶栏加了「网格 / 演讲」分段
控件，坞里加了「参会者」按钮（窄窗口下靠它拉开抽屉），聊天面板从覆盖式浮层搬进侧栏。

**`www/webrtc_sfu/css/style.css`** — `.meeting-stage` 改 flex row；新增 `.meeting-canvas`
（`position: relative`，`padding-bottom: 74px` 给坞留位）；`.grid` 改用
`grid-template-rows: repeat(R, auto)` + `align-content: center` + `overflow-y: auto`；
`.grid > .tile` 与 `.strip > .tile` 加 `aspect-ratio: var(--sfu-tile-aspect)`；窗格圆角 20→14px
并加投影（皮肤 1）；`.strip` 的小窗从 360×202 改成 200×112；新增 `.sidebar` / `.sidebar-tabs` /
`.people-list` / `.people-row` 等；`@media (max-width: 900px)` 里 `.sidebar` 变成从右侧滑出的抽屉。

**`www/webrtc_sfu/js/layout.js`** — 删掉写死的 `columnsFor(count)`；`gridFor` 的签名变成
`gridFor(count, width, height)`，返回 `{columns, rows, tileWidth, tileHeight, emptySlots}`。
算法：从 1 开始往上试列数，取第一个「所有行加起来不超过容器高度」的列数。列数越少每列越宽，
所以第一个放得下的就是窗格最大的。新增导出 `TILE_ASPECT`（16/9）与 `TILE_GAP`（12）——定义在
这里，渲染层把它们写成 CSS 自定义属性，窗格的 `aspect-ratio` 与网格的 `gap` 从那儿读。CSS 里
另有一份兜底默认值（第一次重排之前那一帧要用），所以是两份拷贝：`tests/js/layout.test.js`
里有一条断言直接读那份 CSS，把两边钉在一起。

**`www/webrtc_sfu/js/chat.js`** — `initialState()` 的 `open: 'closed'|'open'` 换成
`tab: 'people'|'chat'`；`openPanel` / `closePanel` 合成一个 `selectTab(state, tab)`。字段数与
迁移数没变，只是取值域变了：未读规则从「面板开着且有焦点」变成「聊天页开着且有焦点」。

**`www/webrtc_sfu/js/client.js`** — `relayoutGrid()` 量容器（`getBoundingClientRect`，不用
`clientWidth`：后者取整，窗格区宽度是分数像素时两者差半像素）后调新的 `gridFor`；新增
`renderSidebar()`（参会者列表）与 `renderViewSwitch()`（分段控件的按下态）；新增
`window.__sfuTestSidebar()`；pin 的事件委托排除名单里加了 `.sidebar`；`session.pinned` 在被 pin
的人离开时一起清掉。

**`tests/js/layout.test.js`** — 列数相关的用例整组重写（容器驱动），pin 相关的用例原样保留。

**`tests/js/chat.test.js`** — 未读转移的用例按 tab 模型重写。

**`tests/integration/test_web_frontend.py`** — 聊天断言从 `open`/`panelOpen` 改成 `tab`；
列数用例改名并加了「换矮窗口列数跟着变」；新增四条用例（参会者列表、视图切换、窄窗抽屉、被 pin 者离开后不留陈旧 pin）；
`rows` 的期望值从 `repeat(3, minmax(0px, 1fr))` 改成 `repeat(3, auto)`。

另外给三条原先只有间接覆盖的验收项补上直接断言：窗格区不出现纵向滚动（比较 `grid` 的
`scrollHeight` 与 `clientHeight`）；参会者列表每一行都带网络质量档位；名单里不出现「主持」
与「共享屏幕」。

## 踩到的坑

**1. 窗格区的宽度是变量，列数不能写死。** 侧栏常驻时窗格区是「视口减 320px」，侧栏收成抽屉
时是全宽。同一串人数在这两种宽度下最合适的列数不同，所以列数必须按容器尺寸算，不能按人数
定。写死的话 9 人在 1280px 宽的窗口里排 3 列刚好，在 640px 宽的窗口里还是 3 列，每格就只剩
一百多像素。

**2. CSS Grid 的 `1fr` 列宽是平均分的，不能为了塞得下而把窗格压扁。** 早先的算法同时算宽
约束与高约束再取较小值，那算出来的是「窗格最多能有多大」，但 CSS 会把每列撑到平均宽度，于是
算出来的几何和实际排出来的对不上。正确的算法是：列宽由宽度定死，列数是唯一能动的旋钮。

**3. 量容器要用 `getBoundingClientRect`，不能用 `clientWidth`。** `clientWidth` 取整，窗格区
宽度是分数像素时两者差半像素，算出来的行高与浏览器实际排出来的对不上。

**4. 行高必须是 `auto`，不能是 `1fr`。** 窗格保持 16:9，高度由宽度推出来；写死 `1fr` 会把窗格
拉成别的比例。代价是 `view["rows"]` 的期望值从 `repeat(3, minmax(0px, 1fr))` 变成
`repeat(3, auto)`。

**5. 排除名单里必须有 `.sidebar`，而且它是唯一的挡板。** pin 的事件委托是
`closest('.tile')`，参会者列表的每一行都长得像窗格。今天点名单不会钉人，靠的是两处巧合：
行用的是 `.people-row`（不是 `.tile`），而且行上没有 `data-seat-id`（`tileIDOf` 拿不到身份就
return 了）。这不是设计，是运气。实测把委托改成认 `.people-row`、同时给行挂上 `data-seat-id`，
只要 `.sidebar` 还在排除名单里，断言照样过；把 `.sidebar` 从名单去掉，断言立刻失败——说明
名单是唯一在挡的东西。所以名单里必须有 `.sidebar`。

**6. 被 pin 的人离开时，`session.pinned` 要一起清掉。** `viewFor` 已经把「不在可见集合里」当成
没有 pin（画面上不会留着空主舞台），但状态本身还记着那个已经不在的人。留着的话
`__sfuTestView()` 报出来的 pinned 不是 null，下一个人进来时 `viewFor` 还要先把这个陈旧身份判掉。

**7. 两人时网格根本不出现，所以没有列数可看。** 正好两个人时布局是「一个大窗 + 一个角落小窗」，
`#grid` 是隐藏的，它的 `grid-template-columns` 停在上一轮的值上。断言列数的用例不能用两个人。

**8. 抽屉关着的时候，选中态要退回参会者页。** 未读规则是「聊天页开着且有焦点才算已读」。窄窗
下抽屉关着时聊天页并不在屏幕上，选中态却还停在聊天页，新消息就会被当成已读，而用户根本没
看见。

## 测试钩子

`window.__sfuTestView()` 不变（`order`、`pinned`、`gridHidden`、`stageViewHidden`、`stageIDs`、
`stripIDs`、`gridIDs`、`columns`、`rows`）。

`window.__sfuTestChat()` 的 `open` 换成 `tab`，`panelOpen` 的含义从「有 .open 类」换成「聊天
面板可见」，另加 `tabDotHidden`（侧栏 tab 上的红点）。

新增 `window.__sfuTestSidebar()`：`{tab, narrow, drawerOpen, peopleCount, rows:[{id, name, text,
self, muted, quality}]}`。断言读它而不是数 DOM：数 DOM 会依赖元素顺序，而顺序是实现细节。

新增 `window.__sfuTestWsSent()`：已经发出的协议帧数（不含保活 ping）。存在的理由是「pin 是纯
本地状态，不发送任何报文」这条要求要能验证：光看协商次数不增长不够——pin 完全可能走一条不碰
SDP 的报文。断言比的是点窗格前后帧数的差，不是绝对值（入会那一下会发一帧 offer）。

## 反向验证

- 列数改回写死的 1/2/3 → 一条布局单测失败
- 去掉 `gridFor` 的高度约束 → 四条布局单测失败
- `chatState.tab` 写回二值 → 两条未读转移单测失败
- 去掉 `session.pinned` 的清理 → 「被 pin 者离开后不留陈旧 pin」断言失败（等 `pinned === null` 超时）
- 把 pin 的委托改成认 `.people-row` 并给行挂上 `data-seat-id`，同时把 `.sidebar` 从排除名单
  去掉 → 「点名单不切换主舞台」断言失败（`pinned` 变成被点的那个人）
  （只做前一半、保留排除名单时断言照样过——排除名单挡住了）
- pin 时改成 `cloneNode` 重建 → 「元素与流同一性」断言失败（票 07 原有）
- CSS 里的兜底默认值改成 18 / 9 → 「两份拷贝一致」的单测失败

另外把这次顺手修好的三处门禁问题记在这里，因为它们都不是票 11 造成的，而是**在票 11 之前门禁
就已经是红的**：

- 信令服务自 ADR-0006 起只从 `sigConf.ini` 读配置、启动参数只剩 `-c`，而浏览器用例还在传旧的
  一串 flag，于是信令服务起不来，整套用例一条都跑不了。改成写一份 ini 再 `-c` 传过去。
- 媒体面的 SRT 默认端口是 9000，用例没改它，于是机器上只要有别的东西占了 9000，媒体面就会
  「Listen on :: 9000 failed」然后整个退出，而失败落在用例看不见的地方：入会请求得到的是
  connection refused。给用例分配一个空闲的 SRT 端口。
- 2026-12-03 引入的两人角落小窗把窗格搬出了 `#grid`，而 11 条用例按 `#grid .tile[...]` 找它们，
  于是全部超时。断言问的是「这个人的窗格在不在、显示什么」，不是「它在不在网格里」，所以改成
  按文档范围找。
