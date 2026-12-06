# 11: 集成套件潜伏红债返修（评审补立）

**Status:** done

**What to build:** 第二轮验证跑集成套件时暴露三处**先于本轮**存在的红债，全绿的前提是把它们修掉。4da5100c 一笔提交完成，此票事后补立，让「测试语义整体翻转」这样的实质改动有票可溯。

三处红债的成因与修法：

1. `test_resolution_flip_toggles_placeholder` 断言停留在 53fb7074 之前的世界观（unresolved 必藏画）。53fb7074 把 `paintTile` 改成可见性跟 `srcObject` 而非 resolved——改的只有 `www/**`，而 `linux_webrtc_sfu` 的 CI `paths` 不含 www，陈旧断言从未在 CI 跑过，只在本地全套跑时炸。断言按 53fb7074 语义重写：视频留在播、占位符保持隐藏、提示保持空——「不得拽走在播的画面」。
2. solo 用例抢跑：`join_as` 只等协商完成，首个 `seat_update` 可能晚于断言。新增 `await_first_layout(page)` 等到 `gridHidden === false` 再断言。
3. 满员 9 席时 chromium 159 的 offer 达 52863B，超过 MediaServer 默认 `maxReqSize` 40960，9 路 offer 全被拒（"Http body size is too huge"）——套件自带 `MEDIA_CONFIG` 补 `maxReqSize=131072`（断言按 128KB 余量设计）。

- [x] 断言翻转（第 1 处）以 53fb7074 的既有决策为据，不引入新语义
- [x] 三处修完本地全套绿（42 用例 + 满员场景）
- [x] CI 盲区已在本票留档：www/** 改动不触发 `linux_webrtc_sfu`，靠它兜底的前端语义须本地全套跑

**验收：** 集成套件对含全部修复的 Release 产物全套通过（exit 0）。

## Comments

**评审补立（Spec 轴）：** 4da5100c 原以 commit message 自述范围，评审指出「测试语义整体翻转无票覆盖」——按 issue-tracker 惯例补立此票，内容以该提交与当时的排障记录为准，无代码改动。
