# Layout 用连续 mid，放弃「每座位固定 Slot」

> **修订（2026-12-18）**：Layout 尾部追加一对 Share Slot（先视频后音频、`recvonly`、`seat_id` 为 JSON `null`），不属于任何 Seat。连续 `mid` 继续成立，m-line 总数由 `2 * max_peers` 变为 `2 * max_peers + 2`；正文中「总数仍是 `2 * max_peers`」等旧计数表述以本修订为准，不再适用。

成员 Layout 里的 `mid` 改为从 0 连续编号，座位身份只由 `seat_id` 表达。放弃原设计的
「Seat k 固定占 `(2k, 2k+1)`」，也就放弃了靠「缺失的 mid 对」反推本人座位。

## 触发这次决定的事实

原设计要求前端按 Layout 写出指定的 `mid`，而浏览器写不出来：

- `RTCRtpTransceiver.mid` 是只读属性，由 `createOffer()` 按 transceiver 创建顺序分配
  `"0"`, `"1"`, `"2"`…，连续且从 0 开始，没有 API 可以指定。
- 要产出稀疏 `mid` 只能改 SDP 文本再 `setLocalDescription`。规范明确要求
  `createOffer()` 的结果逐字节原样交给 `setLocalDescription`（RFC 8829、webrtc-pc
  step 4.2），而 Chrome 正在把这条从「不检查」变成「报错」：整个 m= section 的删除
  自 **M138 起直接被拒**（webrtc issue 416088632），`ice-ufrag`/`ice-passwd` 的改动
  已在 M137–M138 收紧，全面禁止 munging 是已立项的目标（issue 414284082）。
- 因此原设计下，**任何合规实现都通不过 `sdp.Lint`**：Lint 要求 offer 的 `mid` 集合与
  Layout 完全一致，而 Layout 里有洞。这不是前端能不能写好的问题，是这条路不存在。
  依赖它是把「一次协商固定到会议结束」这条核心约束押在一个正在被移除的能力上。

原设计选择稀疏 `mid` 的动机是「Seat k 的位置在所有人的 Layout 里都一样，便于对账」。
这个好处是推断出来的，没有任何代码依赖它：座位绑定、换人、解绑全部按 `seat_id` 索引，
`mid` 只在 binding 里作为「往哪条 m-line 写」出现。

## 决定

`mid` 连续编号：Uplink 固定 audio=0、video=1；其余 Seat 按 `seat_id` 升序、跳过本人，
每座位先 video 后 audio 依次递增。总数仍是 `2 * max_peers`。

本人座位改为从 `seat_id` 集合推出：Layout 装的是「除本人外的全部座位」，所以本人座位
就是 `1..max_peers` 中唯一没被任何 `seat_id` 命名的那个。这个推导在 Go 侧落在
`layout.Layout.OwnSeat()`，端到端测试经 `testkit.SeatFromLayout` 使用它。

前端是另一种语言、另一个进程，只能照抄这条**规则**而不是调用这个函数；因此规则本身在
本节与 `GLOSSARY.md` 里写成可独立实现的表述，不依赖 Go 代码才能读懂。

同时放宽 `sdp.Lint`：允许 offer 里出现恰好 0 或 1 条 `application` m-line，其 `mid` 不得
与 Layout 的 `mid` 冲突，方向不校验。理由是浏览器开 datachannel 时会自己加这一条，且
`mid` 与位置都不可控；而它没有 Seat 语义，不参与任何绑定。

## 代价

**协议字段一个没少，但语义变了。** `Mid.SeatID` 从「辅助字段」升级为「唯一座位标识」。
原来靠 `mid` 数值就能看出座位号，现在必须读 `seat_id`。既有 11 个 Go 测试与端到端脚本
里硬编码的稀疏排列全部改写。

**`application` 的 `mid` 无法预先知道。** 服务端不能校验它是某个特定值，只能校验不冲突。
代价是 Layout 的 `mid` 与 offer 的 `mid` 集合不再严格相等，Lint 的判据从「集合相等」变成
「Layout 的全在，且没有额外音视频 m-line」。

**「Layout Slot」不再是可指代的对象。** 稀疏 mid 时它指「Seat k 固定占 `(2k, 2k+1)`」，
现在 Seat 3 在 Seat 1 的 Layout 里占 `4,5`、在 Seat 2 的里占 `2,3`，位置随成员变化。
该词条已从 `GLOSSARY.md` 删除，改为在 **Layout** 词条里说明座位由 `seat_id` 标识。

## 否定过的替代方案

**前端 munging SDP 写出稀疏 `mid`。** 被规范禁止，Chrome 正在收紧，且即使能跑，也让
「一次协商固定到会议结束」这条约束依赖一个正在消失的能力。

**服务端接受任意 `mid`，靠下标对应座位。** 下标在浏览器里同样受 transceiver 创建顺序
支配，而 `application` 的插入位置会打乱它，比 `seat_id` 显式标注更脆弱。

**把本人座位也下发成一个字段（如 `join_accept.seat_id`）。** 这会白送一次协议改动：
每个下行 `Mid` 已经带 `SeatID`，缺失的那个就是答案，服务端与前端零成本都能算。
