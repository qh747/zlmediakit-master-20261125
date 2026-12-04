# webrtc_sfu 前端原型笔记

原型代码：[`prototype.html`](prototype.html)（单文件，双击即开，数据全 mock，不连信令、不碰摄像头）。
提问与结论是 `/grilling` 四轮追问的产物；范围与实现约束见 [设计文档](../../docs/webrtc_sfu/design.md)。

## 试的问题

「这个会议页该长什么样」。这一问不能在对话里定，因为它是判断而不是事实：
不做出来看不到信息密度和控件位置的差别。所以走 `/prototype` 的 UI 分支。

## 三套结构

| 变体 | 会议页结构 | 聊天位置 | 信息密度取向 |
| --- | --- | --- | --- |
| **A** 顶栏 + 胶片条 | 顶栏承载全部控件；未 pin 时全屏网格，pin 后主舞台 + 底部横向胶片条 | 右侧滑出面板 | 视频优先，控件外置到顶部一条 |
| **B** 侧栏常驻 | 顶栏只留房间名与人数 | 常驻侧栏，与参会者 tab 切换 | 信息优先，永久牺牲 330px 宽度 |
| **C** 全屏 + 工具坞 | 无顶栏，信息压成网格上方一行；控件收进底部浮动胶囊 | 右下浮动抽屉 | 画面优先，控件可隐藏 |

三者在**结构**上互斥，不是配色差异：A 把控件放到画面的上方，B 放到画面的右侧，C 叠在画面上。

## 选择

**A**。

理由（按权重）：

1. 9 人满员时 B 的侧栏会永久吃掉 330px，网格每格更小；会议场景的主任务是看人。
2. A 的顶栏在未 pin 时与视频区完全分离，网格能拿满剩余高度；C 的浮动坞会压住最下一行窗格的底部。
3. A 的聊天面板是覆盖式，关掉就完全不占空间，符合「大部分时间不看聊天」。

## 对实现的连带结论

- **胶片条不是常驻元素。** A 有两种布局：未 pin 时纯网格（`grid-template-columns` 按人数 1/2/3 列），pin 后才出现主舞台 + 底部胶片条。实现时不要把它当固定结构，否则未 pin 状态会多出一条空行。
- **pin 是本地状态**，不进信令协议，退出重进不复原（已与用户确认）。
- 未读用**红点**而非数字角标（用户明确要求），`document.title` 前缀为 `● 房间名 - 会议`，不带数字。
- 分辨率控件在**会议页**而非入会页（用户要求 2 的措辞是「视频会议页面提供」），因此会中切换必须走 `replaceTrack`，不能重新协商。

## 原型自身踩到的坑（实现时会重犯）

视频网格的每一层父级都必须有确定高度：

- C 变体第一版整屏塌陷成 0 高。根因是 `#root` 高度为 `auto`，里面 `inset: 0` 的绝对定位容器没有可解析的父高。
- A 变体则是舞台容器不是 flex 容器，导致子元素 `height: 100%` 失效，网格退回内容高度。

修法是显式高度链：`html/body/#root` 都给 `height: 100%`，flex 中间层用 `flex: 1; min-height: 0`。`grid-template-rows: repeat(n, 1fr)` 只有在父级高度确定时才算得出行高。

## 原型里可见但刻意未实现的部分

说话高亮是每 3.2 秒随机轮换的定时器，真实实现要用 WebAudio `AnalyserNode` 算 RMS —— 因为下行转发会剥离 `audio-level` RTP 扩展（`webrtc/WebRtcSfuTransport.cpp:57-90`），`getSynchronizationSources().audioLevel` 拿不到真实值。

窗格右上角的连接质量点是静态 mock，真实实现读 `getStats()` 的 `inbound-rtp`。

## 如何复看

```
open .scratch/webrtc_sfu_frontend/prototype.html
```

URL 参数可直接打开任意中间态：

- `?variant=A|B|C` —— 变体，或用底部浮动条左右箭头 / 键盘 ← →
- `&screen=meeting` —— 直接进会议屏
- `&pinned=p2` —— 指定被放大的参会者
- `&chat=1` `&people=1` `&unread=1` `&muted=1` `&camoff=1` `&tier=480` —— 组合中间态

## 捕获与清理

按 `/prototype` 的要求，原型本身作为**一手材料**保留，不删。选定 A 后其余两套变体的结构不进主分支；`prototype.html` 留在 `.scratch/`（该目录不参与构建，也不被 `[http] rootPath=./www` 托管），作为「为什么是现在这个形态」的凭据。

## layout-b 变体 B

[prototype-layout-b.html](prototype-layout-b.html) 的变体 B 入选，并落进 `www/webrtc_sfu`。相对这份原型只改了三处：文字开关用眼睛图标（隐藏时划掉，显示时睁开）；麦克风和摄像头开关在开启时图标为绿、关掉时为红，没有设备仍然变淡；底栏顺序是麦克风、摄像头、聊天、麦设备、摄像设备、分辨率。主题和文字开关记在 localStorage。

## 第三轮：会议主界面与视频窗格

原型：[`prototype-meeting.html`](prototype-meeting.html)（单文件，双击即开，数据全 mock）。

前两轮各问了一个问题，都已经定了，不再重问：

- `prototype.html` 问「控件放哪」→ 定为 A 变体：顶栏承载控件，底栏悬浮。
- `prototype-window.html` 问「大窗小窗怎么排」→ 定为 A 变体：未 pin 纯网格，pin 后主舞台 + 底部胶片条。

这一轮问的是剩下没定的两件：

1. **会议主界面**：顶栏、参会者列表、聊天、控件坞分别在哪儿。
2. **视频窗格**：窗格本体长什么样（底色、圆角、名字条、角标、悬停动作）。

「不满意」的是这两块，所以这一轮**不再重画控件的位置**，而是把控件当成已经有答案的东西，
在新结构上重新排一次；窗格则单独开一条可切换的轴。

### 两个维度各自可切

| 维度 | 取值 | 切换方式 |
| --- | --- | --- |
| 主界面结构 | A 焦点舞台+右侧竖胶片 / B 窗格网格+常驻侧栏 / C 媒体墙 | `?variant=`、底部条箭头、键盘 ← → |
| 窗格皮肤 | 1 悬浮卡 / 2 媒体墙 / 3 描边卡 | `?skin=`、底部条按钮 |
| 布局模式 | 网格 / 演讲 | 顶栏分段控件（`?mode=`） |
| 人数 | 1–9 | `?n=`、底部条 ± |
| 面板 | 无 / 参会者 / 聊天 | `?panel=`、底部条按钮、坞里图标 |
| 主题 | 暗 / 亮 | `?theme=`、底部条按钮 |

主界面和皮肤分开切，是为了让用户能**只比一个维度**。三套主界面若各配各的皮肤，
比较的就不是结构而是皮肤。

### 三套主界面结构

| 变体 | 结构 | 视频在哪 | 文字信息在哪 | 控件在哪 |
| --- | --- | --- | --- | --- |
| **A** 焦点舞台 + 右侧竖胶片 | 大窗占满左边，右侧 176px 竖排 16:9 小窗 | 大窗 + 竖胶片 | 面板浮在画面上，不占宽度 | 底部悬浮坞 |
| **B** 窗格网格 + 常驻侧栏 | 左边自适应窗格，右边 320px 常驻栏 | 左侧窗格图 | 右侧常驻栏，与 LiveKit 演示应用同构 | 悬浮在窗格区底部 |
| **C** 媒体墙 | 画面顶天立地铺满，没有顶栏 | 整面墙 | 聊天从右侧滑出，参会者在左下角浮起 | 浮在画面上，鼠标静止自动隐藏 |

三者互斥的地方是**「视频网格在哪一侧」和「文字信息以什么形式存在」**：
A 的右边也是视频，B 的右边是文字，C 两边都不是。

### 三套窗格皮肤

| 皮肤 | 底色 | 圆角 | 名字 | 说话提示 |
| --- | --- | --- | --- | --- |
| 1 悬浮卡 | 暗底 + 细描边 + 投影 | 14px | 半透明胶囊 | 蓝色描边 |
| 2 媒体墙 | 无描边，出血 | 0 | 纯白字加阴影，无底衬 | 蓝色描边 |
| 3 描边卡 | 2px 描边 | 18px | 底部实心页脚条 | 描边变色 + 写出「正在说话」 |

三套皮肤共用同一批假人，所以换皮肤时画面内容不变，能看清差别来自皮肤本身。

### 出图：画面是画的，不是贴的

「摄像头开着」的窗格用内联 SVG 画：渐变背景 + 窗光 + 人像剪影（头、颈、肩，长到画面下沿）
+ 颗粒 + 暗角。不是位图，所以任意尺寸都清楚，深浅主题都成立，改一个人只改一个色相。

两处是踩过坑之后改的：

1. **剪影要按窗格大小缩放。** 同一个 16:9 构图放进大窗，人会被放大成一颗头。
   剪影因此带一个 zoom：大窗 0.78、胶片小窗 1.0、窗格 0.9。
2. **共享屏幕要 letterbox，不能裁。** 裁掉一半的幻灯片没法看，所以共享屏幕那一格用
   `preserveAspectRatio="xMidYMid meet"`，人物格仍用 `slice`。

### 窗格打包算法

列数是算出来的，不是写死的 1/2/3。枚举列数，对每个列数取「宽约束」与「高约束」共同允许的
最大窗格宽度，再挑宽度最大的列数。

顺序很重要。**只按宽度挑列数会漏掉「三列刚好放得下」的情况**：早先那版 9 个人排成 4 列，
每格只有 263px 宽；改成同时受高度约束后是 3 列，每格 353px，一眼就大一号。

这也是现有 `www/webrtc_sfu/js/layout.js` 的 `columnsFor()` 的一个已知短板：那张表把
「9 人 → 3 列」写死了。原型里 9 人确实是 3 列最合适，但那是容器尺寸算出来的结论，
不是人数决定的。真实实现应该把列数改成按容器尺寸算，纯函数部分要跟着改。

### 联网调研的结论（LiveKit / mediasoup / Jitsi / BBB）

调研记录见本文件末尾的「调研原始记录」。对原型有影响的结论有四条。

**1. 主舞台不是「模式」，是钉住状态推导出来的。** LiveKit 的 `VideoConference.tsx` 里
只有一条分支：有 `focusTrack`（钉住的轨道）就渲染 `FocusLayout`（主舞台 + 胶片条），
没有就渲染 `GridLayout`。Jitsi 的 `shouldDisplayTileView()` 同理——钉住某人、
或自动钉住最新的屏幕共享时，切出窗格视图，共享结束再恢复原状态。

> 原型早先把「网格/演讲」做成一个跟钉住无关的开关，于是有两套真相：顶栏说网格，
> 画面却是演讲。**已改成模式由钉住推导**——网格里点某个人就切到演讲并钉住他，
> 点主舞台取消钉住回到网格。顶栏的分段控件只是快捷方式。

**2. 窗格排布有两种流派，都要会。**

| 流派 | 谁在用 | 做法 | 适用 |
| --- | --- | --- | --- |
| CSS 网格 + 自定义属性 | LiveKit | JS 写 `--lk-col-count` / `--lk-row-count`，CSS 写 `grid-template-columns: repeat(var(--lk-col-count), minmax(0,1fr))` + `grid-auto-rows: minmax(0,1fr)` | 只需要选「形状」，让浏览器排 |
| JS 算像素 + flex-wrap | Jitsi | JS 按宽高算出窗格的像素尺寸，CSS 只负责居中与换行 | 窗格尺寸还要反过来影响别的决策（分层、订阅优先级） |

原型用的是 Jitsi 那一套（保持 16:9、算像素）。**本项目选哪套取决于要不要按窗格尺寸选分层**：
ZLMediaKit 这边的分辨率档位是用户手选的，不是自动分层，所以 LiveKit 那一套更轻。

Jitsi 的响应式算法值得抄：枚举列数 `c = 1..min(最大列数, 人数, 25)`，
算 `rows = ceil(人数/c)` 与窗格尺寸，取**覆盖面积最大**的那个，还要求可见窗格不超过 25 个。
比「先按宽度挑、再看放不放得下」稳。想要更简单的版本，Jitsi 也有：
`columns = min(ceil(sqrt(n)), maxColumns)`。

LiveKit 走的是另一条路：一张**布局表**（1×1、1×2 竖、2×1 横、2×2@560、3×3@700、4×4@960、
5×5@1100），选「装得下人数的最小一张」，宽度不够就**递归降级**到更小的表——
宁可少显示几个人，也不让窗格溢出。

**3. 聊天是「格子」还是「盖在画面上的抽屉」，是有分歧的地方。**

- LiveKit：聊天是会议区**旁边的一列**，`display:grid`，宽 `clamp(200px, 55ch, 60ch)`，
  窄屏才变 `position:fixed` 的浮层。参会者列表**默认没有**。
- Jitsi：参会者面板是 315px 抽屉，窄屏变 `100dvh` 全屏。聊天在侧栏里。
- mediasoup-demo：聊天是底部一条输入框，左边一条 36px 的工具竖条，**没有参会者列表**。

原型的 B 变体抄的是 LiveKit 那条路（右侧常驻栏 + 参会者/聊天两个 tab），
A 与 C 走的是抽屉/浮层。**这正是三套变体最核心的分歧：文字信息是占地方还是盖在画面上。**

**4. 有几条便宜但效果好的技巧，可以直接抄。**

- **说话高亮用伪元素描边，不加 DOM。** LiveKit：`.participant-tile::after` 的 border，
  亮起 `transition-delay:0s`、熄灭 `transition-delay:.5s`——亮得快灭得慢，不刺眼。
  mediasoup 分两级：说话的 1px 白边，主讲人的 2px 黄边。
- **主舞台后面垫一层模糊的自己。** Jitsi：`#largeVideoBackgroundContainer { filter: blur(40px) }`，
  5 行代码消掉信箱黑边。
- **工具条从画面下沿升上来，而不是浮在画面上。** Jitsi：
  `bottom: calc(size*2*-1)` → `.visible { bottom: 0 }`，配 `env(safe-area-inset-bottom)`。
- **Firefox 的 flex `min-height:auto` 要显式压掉。** 滚动容器里的 flex 子项不加
  `min-height:0; min-width:0`，在 Firefox 上不缩。
- **`object-fit: cover` 到处都是**，本地预览额外 `transform: scaleX(-1)` 镜像。
- **容器查询（`container-type: inline-size` + `@container`）是 2026 年的做法**：
  窗格网格按**自己所在的容器**而不是视口来重排。聊天一开、侧栏一收，网格自己会重排。
  LiveKit 和 Jitsi 目前都还在用 JS 量尺寸。

### 现状与遗留

- 原型已落在 `.scratch/webrtc_sfu_frontend/prototype-meeting.html`，双击即开。
- **已选定 B 变体 + 皮肤 1**，12 项决策如下，已落进 `www/webrtc_sfu/`（票 11）。

| # | 决策 | 取值 |
| --- | --- | --- |
| 1 | 主界面结构 | B：窗格网格 + 常驻侧栏 |
| 2 | 窗格皮肤 | 1 悬浮卡（圆角 14px + 细描边 + 投影 + 名字胶囊） |
| 3 | 钉住后布局 | 演讲模式：大窗占上方 + 其余人排一行小窗在下方 |
| 4 | 参会者列表深度 | 只读 |
| 5 | 参会者列表内容 | 名字 + 麦克风状态 + 网络质量 + 「你」标记（不加主持/共享屏幕——模型里没有这两个概念） |
| 6 | 窄窗行为 | 侧栏变浮层抽屉，阈值 900px |
| 7 | 列数算法 | CSS Grid `repeat(N, minmax(0,1fr))`，N 按容器宽高算；窗格 `aspect-ratio:16/9` 不裁切 |
| 8 | 控件坞 | 浮在窗格区底部居中（不是视口居中） |
| 9 | 顶栏 | 现有顶栏不动，右侧加「网格/演讲」分段控件 |
| 10 | 聊天状态机 | `open: 'closed'\|'open'` → `tab: 'people'\|'chat'` |
| 11 | 未读红点 | 坞的聊天按钮 + 侧栏聊天 tab 两处都有 |
| 12 | 两人房间 | 保留现有 PiP 特例（大窗 + 角落可拖动小窗） |

另有两项自行决定并说明理由：**侧栏底部不加「邀请/复制链接」**（无邀请 API、URL 不带房间名，
两个死按钮比没有更糟）；**底部小窗固定 200×112（16:9），一行排不下横向滚动**。

- 折进产品时连带改了两处：`layout.js` 的列数规则从写死的 1/2/3 改成按容器尺寸算
  （`gridFor(count, width, height)`）；`chat.js` 的 `open` 字段改成 `tab`（`'people'` / `'chat'`）。
- 决定与取舍记在 [`docs/adr/0007-side-column-and-adaptive-grid.md`](../../docs/adr/0007-side-column-and-adaptive-grid.md)。
- 票：[`issues/11-side-column-and-adaptive-grid.md`](issues/11-side-column-and-adaptive-grid.md)。

## 调研原始记录

调研的是 2025–2026 年的实际源码，不是二手博客。`raw.githubusercontent.com` 在本沙箱
不可达，改用 jsDelivr 的 GitHub 镜像读源码。搜索引擎基本被挡，所以几乎全部锚在
一手源码与官方文档上。

### LiveKit（`livekit/components`，原 `components-react`）

| 读到的文件 | 结论 |
| --- | --- |
| `packages/react/src/prefabs/VideoConference.tsx` | 有钉住轨道走 `FocusLayout`（`CarouselLayout` + `FocusLayout`），没有走 `GridLayout`。屏幕共享出现且没显式钉住时自动钉住最新的共享，共享结束取消钉住、自动回到网格 |
| `packages/core/src/helper/grid-layouts.ts` | 布局表 `GRID_LAYOUTS`：1×1、1×2(竖)、2×1(横)、2×2@560、3×3@700、4×4@960、5×5@1100。`selectGridLayout()` 按 `maxTiles` 排序后选最小的装得下人数的；宽度不够就递归降级到更小的表。竖版与横版分开列，容器是横的就用 2×1 |
| `packages/react/src/hooks/useGridLayout.ts` | 量出容器尺寸后写 `--lk-col-count` / `--lk-row-count` 两个自定义属性 |
| `packages/styles/scss/components/layout/_grid-layout.scss` | `grid-template-columns: repeat(var(--lk-col-count), minmax(0,1fr)); grid-auto-rows: minmax(0,1fr);` 两轴都是 `minmax(0,1fr)`，`minmax(0,…)` 是 `<video>` 不撑破轨道的关键 |
| `packages/react/src/components/layout/GridLayout.tsx` | 分页：`PaginationIndicator`（底部居中一排圆点）、`PaginationControl`（左右箭头）、`useSwipe`（滑动翻页）、`useVisualStableUpdate`（轨道重排时窗格不乱跳） |
| `packages/styles/scss/components/layout/_focus-layout.scss` | `grid-template-columns: 1fr 5fr`（胶片条 : 主舞台）；600px 以下换成 `grid-template-rows: 5fr 1fr` 并用 `order` 让主舞台在前。`pip-track` 是**主舞台画面内部的绝对定位小窗**，宽 20%，不是独立 DOM |
| `packages/styles/scss/components/layout/_carousel-view.scss` | 胶片条：`aspect-ratio: 16/10; scroll-snap-align: start;`，方向按容器宽高推断，`--lk-max-visible-tiles` 由 JS 算 |
| `packages/react/src/prefabs/ControlBar.tsx` + `prefabs/control-bar.scss` | 底部一条 flex 居中，按钮序：麦克风（带设备菜单）、摄像头（带设备菜单）、屏幕共享、聊天、设置、离开。窄屏收成纯图标；**聊天打开时阈值从 760px 放宽到 1000px** |
| `packages/styles/scss/prefabs/chat.scss` | 聊天是**并列的一列**不是浮层：`display:grid; grid-template-rows: 头 1fr 工具条; width: clamp(200px, 55ch, 60ch); border-left`，600px 以下才 `position:fixed` |
| `packages/styles/scss/components/participant/_participant-tile.scss` | 说话高亮是 `::after` 描边，亮起 delay 0s、熄灭 delay .5s；`data-speaking` / `data-video-muted` / `data-quality` 三个数据属性驱动 |
| `packages/styles/scss/themes/huddle.scss` | 2025 新主题，按钮全圆形、窗格 `aspect-ratio: 1/1` |

**LiveKit 组件库默认没有参会者列表。** 参会者只以窗格形式存在于网格里，聊天是唯一的侧栏。

### mediasoup-demo（`versatica/mediasoup-demo`）

| 读到的文件 | 结论 |
| --- | --- |
| `app/src/scss/components/Peers.scss` | 窗格**固定 450×382px**，`flex-flow: row wrap; justify-content:center; align-items:center; align-content:center`。它不做自适应缩放，只靠换行 |
| `app/src/components/Peers.jsx` | 说话高亮分两级：`.speaking` 1px 白边、`.active-speaker` 2px 黄边。手机端 `.active-speaker { order: 1 }`，主讲人排到最上面 |
| `app/src/scss/components/PeerView.scss` | `video { object-fit: cover }`，本地预览 `.is-me { transform: scaleX(-1) }`；名字条用一层 `linear-gradient` 压暗；音量是右边一条 10px 的分级条；信息框用 `transform: scale(0)` + `opacity:0` 收起而不是 `display:none`；网络错误时 `filter: grayscale(100%) brightness(135%) blur(5px)` |
| `app/src/components/Room.jsx` + `Room.scss` | 本地预览是**网格外的独立小窗**（`.me-container`）；聊天是底部输入框；左边一条 36px 的工具竖条（隐藏视频/静音音频/重启 ICE），**不是参会者列表** |

mediasoup-demo 是 demo 级实现：没有钉住、没有主舞台、没有参会者列表、窗格不缩放。
能抄的是**分两级的高亮**和**本地预览放在网格外**。

### Jitsi Meet（`jitsi/jitsi-meet`）

| 读到的文件 | 结论 |
| --- | --- |
| `react/features/video-layout/functions.any.ts` | 四种布局：水平胶片条、窗格视图、竖胶片条、舞台胶片条。`getCurrentLayout()` 靠 `shouldDisplayTileView()` 决定。**窗格视图在 3 人以上是默认**；钉住某人、有人在编辑共享文档、在播 YouTube、正在录制、或有屏幕共享且开启了自动钉住时，都切出窗格视图。**1 对 1 通话永远不是窗格视图** |
| `react/features/video-layout/functions.web.ts` | 响应式列数：`columns = floor(可用宽 / minWidth)`，`minWidth = 比例 * minHeight`。非响应式用 `columns = min(ceil(sqrt(n)), maxColumns)`。响应式版本枚举列数 `c = 1..min(maxColumns, n, 25)`，取**覆盖面积最大**的那个，平手时看可见人数是否更接近 25 |
| `react/features/filmstrip/constants.ts` | 窗格 16:9；`TILE_PORTRAIT_ASPECT_RATIO = 1/1.3`；最小高度 150/200；最大列数 5、绝对上限 7；默认可见 25 个；网格间距 14；舞台胶片条最多 6 人、默认高 180；竖胶片条默认宽 120、180 以上开始把主舞台挤开而不是盖住；胶片条 300 以上从一列变网格；工具条高 72/60 |
| `react/features/filmstrip/components/web/StageFilmstrip.tsx` | 舞台胶片条复用普通胶片条组件，只是 `filmstripType = STAGE`，内容只放**活跃参与者**（最近说话或被钉住），上限 6 人，顶部面板可拖动改宽 |
| `react/features/filmstrip/components/web/MainFilmstrip.tsx` | **布局几何算在 Redux 里**（`tileViewDimensions` / `verticalViewDimensions` / `horizontalViewDimensions` / `stageFilmstripDimensions`），组件只负责渲染。`verticalViewDimensions` 里还嵌了一个 `gridView` 变体 |
| `css/filmstrip/_tile_view.scss` | 注释直说：窗格尺寸由 JS 按列数与窗宽算，行由 flex 换行产生。`overflow: hidden auto !important` 处理滚动 |
| `css/filmstrip/_vertical_filmstrip.scss` | 胶片条 `position: fixed`，注释解释原因：里面的 popper 菜单要能逃出滚动容器。还有 Firefox 的 `min-height:0; min-width:0` 修正 |
| `css/_videolayout_default.scss` | `#largeVideoBackgroundContainer { filter: blur(40px) }`——主舞台后面垫一层模糊的自己 |
| `css/_toolbars.scss` | `.new-toolbox { bottom: calc(size*2*-1) } .visible { bottom: 0 }`，工具条从画面下沿升上来；`pointer-events:none` 外层 + `all` 内层；`env(safe-area-inset-bottom)`；500px 以下全宽 `space-evenly`、圆角归零 |
| `react/features/participants-pane/components/web/ParticipantsPane.tsx` | 315px 抽屉，60px 固定头，580px 以下 `position:fixed` + `100dvh` 全屏。**内容是分段堆叠，不是 tab**。打开时把焦点移进面板，关闭时还回去 |

### BigBlueButton（只读了官方文档，没读源码）

BBB 4.1 把四种布局（`CUSTOM_LAYOUT` / `SMART_LAYOUT` / `PRESENTATION_FOCUS` / `VIDEO_FOCUS`）
合并成一个 `UNIFIED_LAYOUT`，删掉了布局选择弹窗和推送布局按钮；导航、侧栏、操作条都重做了。
BBB 3.0 的说法是「统一布局在演示时像自定义布局，不演示时像网格布局」。

**这条是趋势的证据：舞台视图正在从「一种模式」变成「一种状态」。** LiveKit（钉住推导）、
Jitsi（钉住/人数推导）、BBB（统一布局按有无演示变形）三家收敛到同一件事，
而 BBB 直接把「模式选择」这个概念删了。

### 现代 CSS（读了 MDN 两页）

- 容器查询：`container-type: inline-size` + `@container (width > 700px)` + `cqi/cqw` 单位。
  窗格网格按**自己所在的容器**重排，聊天一开、侧栏一收就自动重排。
  不支持的浏览器用 grid/flex + 媒体查询近似。
- `:has()`：2023 年 12 月起 Baseline。可以在 CSS 里根据有没有某个子元素切换房间外观，
  不用 JS 维护布局状态。注意不能嵌套、不能用在伪元素上、性能上别拿 `body` 当锚点。

`subgrid` / `@scope` / `content-visibility` 这几页本次没读，属于标准参考。

### 调研里没能覆盖的

Daily.co、Whereby、Around、Discord、Google Meet 的内部实现**没读**。原因：`support.google.com`
与 `discord.com` 在本沙箱网络不可达，Daily 的 prebuilt 布局文档路径 404，
可用的搜索引擎（cn.bing.com）对 UI/CSS 类查询返回的结果很弱。
这些产品的情况属于一般性了解，**没有在本次调研中核实，不要当结论用**。

## 第四轮：Host / 口令 / 录制 UI

原型：

- [`prototype-host-record.html`](prototype-host-record.html) — 主机交互与入会（三套结构）
- [`prototype-host-record-c-rows.html`](prototype-host-record-c-rows.html) — C 底下的参会者单行
- [`prototype-host-record-preview.html`](prototype-host-record-preview.html) — 录制完成预览落点

### 在试的问题

规划落地后前端新增：Room 口令眼睛与复制链接、Host 禁麦镜/转让/录制、参会者单行状态、录制完成预览。要定的是**结构**，不是配色。

### 选择

| 面 | 选定 | 含义 |
| --- | --- | --- |
| 主机交互 | **C**（`prototype-host-record`） | 悬停 Tile 出操作轨；录制中顶部胶囊 |
| 录制预览 | **B**（`prototype-host-record-preview`） | 预览嵌在 **Sidebar 底部托盘**，窗格区零遮挡；禁止全屏遮罩 |
| 参会者行 | **A 尾簇紧挨**（`prototype-people-row-bars`） | 单行：左主持徽标+名+「你」；右 〔麦〕〔摄〕〔信号格〕；质量用现网 `SfuQuality.iconFor`，不用圆点 |
| 入会 / 链接 | **会中链接 B**（`prototype-join-link-in-meeting`） | 入会：口令眼睛；口令 placeholder **「字母或数字」**（无 `-`/`_`，与规划 charset 一致）；**无**链接；加入按钮不变。会中：顶栏链接图标 + 弹出复制 |
| Host-muted | **B 改：标题下临时条**（`prototype-host-muted`） | 风格近 toast/B：在会议标题下方出临时提示，数秒后消失；带关闭；**不**常驻。恢复仍靠自己开麦/开摄 |

### 对实现的连带结论

- Host 的录制 / 禁麦 / 禁摄 / 转让 **不进** Sidebar 行内按钮；列表只读状态，动作在 Tile rail。
- 预览关闭后托盘消失，Sidebar 参会者列表收回高度；下载与关闭都在托盘内。
- 录制中顶栏/胶囊「正在录制」与预览托盘互斥：停录后胶囊消失、托盘出现。
- 房间链接只在会议屏提供；入会屏不出现链接 UI。

本轮的 HTML 原型（`prototype-host-record.html`、`prototype-host-record-c-rows.html`、`prototype-host-record-preview.html`、`prototype-people-row-bars.html`、`prototype-join-password-link.html`、`prototype-join-link-in-meeting.html`、`prototype-host-muted.html`）在功能落地后已删除。上表仍是结构结论。会中「链接」落地时改成点击即复制，不再使用弹出层。



