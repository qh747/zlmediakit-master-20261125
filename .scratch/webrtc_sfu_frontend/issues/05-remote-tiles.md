# 05: 远端窗格

**Status:** done

**What to build:** 会议屏按 `seat_update` 渲染在场的人，把每一路远端流绑到它对应的窗格上。

对使用者可见的效果：两个浏览器先后入会，双方都看到对方的画面与名字；有人离开时窗格消失，有人补位时
新窗格出现；还没推流的人显示「接入中」占位而不是黑块。

**Blocked by:** 04

- [x] 会议屏按 `seat_update` 的座位表渲染窗格，数量随在场人数变化
- [x] 空座位不渲染窗格，也不留占位
- [x] `ontrack` 按 `mid` 绑定到对应窗格，不按到达顺序
- [x] `resolved` 为假的座位显示「接入中」占位，仍显示该座位的用户名
- [x] 流到达后占位被替换为视频，无需重新入会
- [x] 流随后消失（发布者退会但座位仍在）时退回占位，不残留冻结帧
- [x] 自己那一路标出「本地预览」，不与远端混淆
- [x] 同一座位重复的 `seat_update` 幂等，不产生重复窗格
- [x] 接缝断言：第二个浏览器入会后，第一个的窗格数量增加一个且出现对方名字
- [x] 接缝断言：一方离开后，另一方的窗格数量减少一个
- [x] 接缝断言：先入会的人在新成员推上流之前显示占位而非黑块

## 实现说明

### 窗格以 `seat_id` 为键

`mid` 固定，但它标识 Layout 里的一条 m-line，不标识座位。座位换人时 `mid` 与 `seat_id` 都不变，
变的是 `user_id`。所以窗格的身份是 `seat_id`，`mid` 只用来查「这个座位的下行流挂在哪」。

`seat_id → {video_mid, audio_mid}` 从 `join_accept` 的 `layout.mids` 建一次，整场会议有效。
反查表 `mid → seat_id` 同时建出，`bindRemoteTrack` 收到 track 后据此把流挂到已存在的窗格上。

### 渲染朝目标集合对齐，不按事件追加

`seat_update` 是整房快照且可能重复（接管推一份，随后 `resolved` 翻转又推一份）。`renderSeats`
先算出应该存在的座位集合，再对齐已有窗格：多余窗格移除，缺的创建，同名座位只更新状态。
重复快照因此天然幂等，座位换人也只是同一窗格里换名字与流。

### 踩到的三个坑

**Layout 里没有本人那个座位号。** 第一版测试硬编码 `seat_id: '1'`，而 `max_peers=2` 且测试用户
坐 1 号时，Layout 只含座位 2。`bySeat['1']` 不存在，`attachStreamToSeat` 静默返回，断言退化成对
空窗格的检查。反向验证时它不失败，才暴露出来。测试改为从 Layout 取真实存在的下行座位（`__sfuTestFirstDownlinkSeat`）。

**入会屏先显示，协商后完成。** `join_accept` 一到就 unhide 会议屏，而 `startMeeting` 里的抓流与
建 transceiver 是之后才跑完的。测试若在会议屏出现时就断言，会读到尚未赋值的 `session.layout`。
`join_as` 改为等 `__sfuNegotiationCount === 1`。这一条造成了 1/3 概率的偶发失败。

**`play()` 被拒不等于没有画面。** 原实现把 `play()` 的拒绝当作「无画面」而退回占位。无头
Chromium 里 `play()` 稳定被拒，于是远端画面一次都不会显示——而这在真实浏览器里也会发生
（自动播放策略、无用户手势）。占位表达的是「这个人还没有画面」，与「浏览器没自动播」是两件事，
不能合并。现改为只有 video track 是否存在决定占位。

## 反向验证

断言必须先证明能失败：

| 破坏 | 期望失败 | 实测 |
| --- | --- | --- |
| 「按 `seat_id` 复用窗格」改成「每次新建」 | 重复快照产生 2 个窗格 | 失败，`second: 2` |
| `resolved` 为假时不隐藏 video 元素 | 冻结帧断言 | 失败，`video_hidden: False` |

第二条第一次改坏后**仍然通过**，原因是当时 `resolved: true` 下根本没有画面（没有 video track），
`video_hidden` 本来就为真，两种状态无法区分。改用 canvas 造一条确定带 video track 的流之后，
反向验证才如期失败。

## 验证

```
$ python tests/integration/test_web_frontend.py --media-server ... --signaling ...
ok wrong password stays on the join screen with '房间口令不正确'
ok joined with exactly one muted local preview and one negotiation
ok joined in listen-only mode with '摄像头与麦克风都不可用，以只听模式入会'
ok second joiner appears on the first with a placeholder
ok first member appears on the second
ok departure removes the tile
ok repeated seat_update is idempotent
ok resolution flip toggles picture and placeholder
all browser seam assertions passed
```

连跑 4 次全过。仍未验证的部分与票 04 相同：沙箱禁止浏览器绑定 UDP，ICE 建不起来，真实媒体
是否出画必须在允许 UDP 的环境人工验收。

## 提交

`feat(web): 按 seat_update 渲染远端窗格与接入中占位`
