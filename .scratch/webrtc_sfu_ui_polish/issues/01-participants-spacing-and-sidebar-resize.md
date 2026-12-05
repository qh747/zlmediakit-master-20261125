# 01: 参会者行图标间距 + 侧栏拖拽加宽

**Status:** done

**What to build:** 两个面板观感改动：①参会者行里麦克风、摄像头、信号格三个图标的间距从 2px 调到 8px；②侧栏（参会者/聊天同栏双 tab）左缘出现拖条，按住左右拖可加宽/收窄，宽度持久化，刷新与下次入会仍是拖后的宽度。

对使用者可见的效果：列表里三图标不再挤成一团；侧栏不再被 320px 写死，想要更宽的名单或聊天面板时拖一下即可，窗格网格随新宽度自动重排列数。

**修订的既有决策：** ADR 0007 与前端票 11 选了「常驻栏永久占 320px」。本票把它改成「默认 320px、用户可拖宽（280px~min(600px,45vw)）」，新增 `docs/adr/0009-sidebar-user-resizable.md` 记录，0007 原文不改写。GLOSSARY.md 的 Sidebar 词条同步。

- [x] `style.css` `.people-status` 的 `gap: 2px` → `8px`（唯一控制点，行高不变）
- [x] `index.html` 侧栏内加左缘拖条元素；`client.js` 用 PiP 拖拽骨架（setPointerCapture + 5px 移动阈值）实现拖宽
- [x] 宽度夹取 [280px, min(600px, 45vw)]，min/max 作为 JS 常量一处定义
- [x] 仅 >900px 常驻态可拖（pointerdown 复查 isNarrow；断点媒体查询把手柄 display:none）
- [x] 拖动中以 rAF 节流 `renderLayout()` 重排列数
- [x] 宽度经 `remember('sfu-sidebar-width')` 持久化（pointerup 才存，pointercancel 不留半截），脚本加载时读回
- [x] 320px 保留为无存储值时的默认；`.sidebar` 注释改写并指向 ADR 0009；只写 flex-basis 不写 width（抽屉态断点不被内联值顶掉）
- [x] 新增 ADR 0009；GLOSSARY.md Sidebar 词条更新

**验收：** 列表三图标有明显呼吸感且行高不变；拖条仅在常驻态出现，拖动时网格实时重排，松手后刷新页面宽度保留；≤900px 抽屉态无拖条、宽度不受存储值影响。

## Comments

- code-review（规格轴）：初版 endSidebarDrag 把 pointercancel 当 pointerup 一样持久化，与本票及 ADR 0009 拍板的「中断不留半截宽度」相悖（注释写的是一回事、做的是另一回事）。已修：cancel 退回拖前宽度且不持久化。
