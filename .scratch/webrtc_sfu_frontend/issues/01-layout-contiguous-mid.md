# 01: Layout 改连续 mid，Lint 容忍一条 application

**Status:** done (commit 9c37813c)

**What to build:** 信令服务下发的 Layout 改为连续 mid 编号，使浏览器 `createOffer()` 按 transceiver 创建
顺序分配的 mid 天然就与之吻合；同时接受恰好一条浏览器自动加入的 `application` m-line。

对使用者可见的效果：一份按 `join_accept` 的 Layout 老老实实建 transceiver 再 `createOffer()` 的
offer，能通过 Lint 并被媒体面接受 —— 而今天是必须改 SDP 文本才可能通过，那在浏览器里做不到。

Blueprint：[prototype-notes.md](../prototype-notes.md) 说明为什么放弃原设计里的稀疏 mid。

**Blocked by:** None (can start immediately)

- [ ] Uplink 仍是 audio=0、video=1（顺序不变，因为这两个 mid 与协议无关，改它没有收益）
- [ ] 下行按 `seat_id` 升序、跳过本人座位，每座位先 video 后 audio 依次递增；总数仍为 `2 * max_peers`
- [ ] `Mid.SeatID` 保留；前端与测试辅助都靠它定位座位，mid 不再编码座位号
- [ ] 本人座位改由「`1..max_peers` 中不在 SeatID 集合里的那个」推出；不得为此新增协议字段
- [ ] Lint 对音视频 m-line 的数量、mid 集合、方向做与现在一样严格的比对
- [ ] Lint 允许 `application` m-line 出现 0 或 1 条；超过 1 条仍判 `BAD_LAYOUT`
- [ ] `application` 的 mid 与 Layout 任一 mid 冲突时判 `BAD_LAYOUT`
- [ ] `application` 的方向不做校验（浏览器可能给 `sendrecv`、`inactive` 或省略属性）
- [ ] 测试辅助的 SDP 构造器能为「Layout 的 m-line + 一条 application」生成 offer，供后续票复用
- [ ] 假媒体面接缝覆盖：连续 mid 的编号顺序、application 的 0/1/2 条三条路径、mid 撞车被拒
- [ ] 真 MediaServer 的端到端脚本从稀疏 mid 改为连续 mid，仍然通过
- [ ] `GLOSSARY.md` 里把 Layout Slot 写死成 `(2k, 2k+1)` 的定义已改写
- [ ] 设计文档 §6.1 的 Layout 示例已改为连续 mid（3 座位房间里坐 2 号位的人现在是 `0..5`）
- [ ] ADR 记录放弃稀疏 mid 的取舍，以及 SDP munging 被规范禁止、Chrome 正在收紧的依据
- [ ] 既有 Go 测试全部改为新编号；断言「mid 集合等于某稀疏排列」的用例改写为断言 SeatID 集合

## Comments

### 2026-11-30 完成

commit `9c37813c`。`go test ./...` 全绿，`gofmt`/`go vet` 干净。

实现中的四处偏离，都已核实：

1. **`OwnSeat() (int, bool)` 而非 `Seat() int`。** 0 不是合法 `seat_id`（从 1 起），拿它当
   「没有洞」的哨兵会让调用方误判成「本人占 1 号」。改成双返回值。`seat_id` 不是十进制时
   panic：`Build` 永远不会产出这种 Layout，静默跳过会误报错误座位。
2. **删除 `GLOSSARY.md` 的 `Layout Slot` 词条，合并进 `Layout`。** 连续编号下「Seat k 固定在
   每个 Layout 里占同一位置」已不成立（Seat 3 在 Seat 1 的 Layout 里占 4,5、在 Seat 2 的里
   占 2,3），而该词条的旧语义正是被放弃的性质。留一个自相矛盾的定义比删掉更糟。
3. **`testkit` 增加 `OfferForWithDataChannel` / `AnswerForWithDataChannel` / `SeatIDs`。**
   原先是两个测试各手搓一遍 `append(Section{Kind:"application"})`，正是 AC9 要求能复用的。
   同时删掉 `sdp_test.go` 里 `sectionsOf` 的本地副本与 `layout_test.go` 里已无调用方的 `midSet`。
4. **`design.md` §7 的 `webrtc_sfu_bind` 示例改为只列 Seat 1 和 3。** 原示例列了全部三个座位，
   但 Layout 永不包含本人座位，那段示例与 §6.1 本来就自相矛盾。

反向验证：把 `sdp.go` 的 application 容忍逻辑还原成改前行为后，
`TestOfferWithApplicationMLineIsAccepted` 报 `want answer` 失败；恢复后通过。
