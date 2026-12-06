# 09: 去掉聊天面板关闭按钮

**Status:** done

**What to build:** 聊天面板标题行下方的「×」关闭按钮（点击切回参会者列表页）删除。切回参会者页仍有侧栏 tab 与坞里的聊天按钮两条路。

- [x] 删 `index.html` 的 .chat-head 整 div（只含该按钮），留一条指向两条剩余路径的注释
- [x] 删 `style.css` 的 .chat-head 与 .chat-close 两块
- [x] 删 `client.js` 元素引用与绑定（含 btnChat 焦点补偿）
- [x] `closeChat()` 保留（坞按钮 `toggleChat` 仍在调）；`chat.js`/`chat.test.js` 零改动，26/26 全过
- [x] 集成测试 #btn-chat-close 关闭路径删掉，坞按钮收起路径保留；全仓 grep 无残留引用

**验收：** 聊天面板顶部无 ×；点侧栏「参会者」tab 与坞聊天按钮均可切回；抽屉态收抽屉走 btn-sidebar-close，不受影响。

## Comments
