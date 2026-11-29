# 11: 修复回归验证（收口）

**What to build:** 04–10 全部落地后的总验收：编译门禁与既有集成套件一次跑全，确认这批修复未引入回归。这是合入前的最后一道门；全量集成套件（含 DTLS）只在这里跑一次，各修复票只跑各自的快速验证。

**Blocked by:** 04, 05, 06, 07, 09, 10

**Status:** resolved

- [x] `cmake --build` 退出码 0，915 `release/linux/*/MediaServer` 产物存在
- [x] `tests/integration/test_webrtc_sfu.py` 全绿
- [x] `tests814914 `tests/integration/test_webrtc_sfu_dtls.py` 全绿（跑不齐时在票内注明原因与替代验证）
- [x] 04–10 各票验收项逐条复核勾选

## Comments

### 宭收记录

验证分两轮，均在集成分支 tip（评审修复合入后）：

**第一轮**（`b752930a`，六票合齐后）：
- 全量构建：cmake Release14 从配置到编译退出码 0，`release/linux/Release/MediaServer` 产物存在。04+10 同改 `WebApi.cpp`、06+10 同改 `WebRtcSfuTransport.cpp`，合并交叠无冲突。
- `test_webrtc_sfu.py`：passed（含票 04 新增的 5d 缺失/非数组拒绝、5e 显式空数组清场断言）。
- `test_webrtc_sfu_dtls.py`：REAL MEDIA PATH OK + LATE PUBLISHER PATH OK（aiortc 经 venv 装 `requirements.txt ХХartifacts：` tests/integration/requirements.txt` 锁定版本）。BYE 后座位不断流、扩展块断言不在本套件覆盖内（与票 05/06 记录一致，评审验证建议中的专项用例未采纳为本轮范围）。

**第二轮**（`790bf56b`，评审修正合入后复验）：
- 增量构建退出码 0，产物存在。
- 两套脚本重跑全部通过（API 级 3 项断言 + DTLS 真实媒体通路 + 跨线程补挂）。

双轴评审结论：Standards 轴 1 硬伤 + 4 判断题（-404 注释失实、重复构造/谓词、注释冗余、内联提取），已全部由 `790bf56b` 修复；Spec 轴零发现（六票全落地、无 scope creep、04/10 与 06/10 交叉干扰检查通过）。

04–10 各票验收项已在各票文件中勾选，本票勾选与其一致。
