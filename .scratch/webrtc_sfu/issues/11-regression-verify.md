# 11: 修复回归验证（收口）

**What to build:** 04–10 全部落地后的总验收：编译门禁与既有集成套件一次跑全，确认这批修复未引入回归。这是合入前的最后一道门；全量集成套件（含 DTLS）只在这里跑一次，各修复票只跑各自的快速验证。

**Blocked by:** 04, 05, 06, 07, 09, 10

**Status:** ready-for-agent

- [ ] `cmake --build` 退出码 0，且 `release/linux/*/MediaServer` 产物存在
- [ ] `tests/integration/test_webrtc_sfu.py` 全绿
- [ ] `tests/integration/test_webrtc_sfu_dtls.py` 全绿（跑不齐时在票内注明原因与替代验证）
- [ ] 04–10 各票验收项逐条复核勾选

## Comments
