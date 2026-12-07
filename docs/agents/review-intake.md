# Review Intake: 外部评审报告的核实规范

External review reports (OCR output, human reviews, conclusions from another agent) enter this repo's workflow only through this gate.

## 为什么要核实

评审报告是**信源，不是规格**。本仓实测：一份 7 条发现的评审报告，核实后 1 条完全失实、1 条部分失实。照单全收会浪费实现者工时、引入无效改动。

## 逐条核实

对每条发现，读源码给出三档结论之一，必须引用源码（文件、行号或函数名）作为论据，不能复述评审报告自身的推理：

| 结论 | 含义 | 后续动作 |
| --- | --- | --- |
| `verified` | 指控行为/危害属实 | 立修复票 |
| `partially-verified` | 部分属实，范围需收窄 | 立票，票面写明核实后的真实边界 |
| `refuted` | 不属实 | 立核销票（`Status: wontfix`），核销论据写进票内，防止同一"缺陷"被重复报告 |

核实任务是找到"X 会导致 Y"链条上缺失的那一环。本仓两次核销/收窄都靠这一步：weak_ptr 防住了悬垂回调（`3rdpart/ZLToolKit/src/Util/RingBuffer.h` 派发器对 reader 只持弱引用），收包侧早已就地剥离 mid 扩展（`webrtc/WebRtcTransport.cpp` `onRtp` 的 clearExt）。

## 何时可以跳过

无。评审报告不核实就不立票——尤其高危条目，因为错误的"高危"最消耗工时。

## 与 issue tracker 的衔接

核销票也是票：编号、文件格式与修复票一致，只是 `Status: wontfix` 且验收项是"论据留档、零代码改动"。写法见 `issue-tracker.md`。核销论据写在票内并引用源码（本仓例：`webrtc/WebRtcTransport.cpp` 的 `onRtp` 就地剥离 mid，见上文「逐条核实」）。
