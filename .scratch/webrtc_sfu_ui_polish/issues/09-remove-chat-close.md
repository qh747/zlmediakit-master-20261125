# 09: 去掉聊天面板关闭按钮

**Status:** ready-for-agent

**What to build:** 聊天面板标题行下方的「×」关闭按钮（点击切回参会者列表页）删除。切回参会者页仍有侧栏 tab 与坞里的聊天按钮两条路。

- [ ] 删 `index.html:245-248`（.chat-head 整个 div 只含该按钮）
- [ ] 删 `style.css:1015-1038`（.chat-head 与 .chat-close 两块）
- [ ] 删 `client.js:118` 元素引用与 `:4639-4645` 绑定（含 btnChat 焦点补偿）
- [ ] **`closeChat()` 保留**（坞按钮 `toggleChat` 仍在调）；`chat.js`/`chat.test.js` 零改动
- [ ] `tests/integration/test_web_frontend.py:1640-1646` 的 #btn-chat-close 关闭路径删掉（保留 1636-1638 坞按钮收起路径）

**验收：** 聊天面板顶部无 ×；点侧栏「参会者」tab 与坞聊天按钮均可切回；抽屉态收抽屉走 btn-sidebar-close，不受影响。

## Comments
