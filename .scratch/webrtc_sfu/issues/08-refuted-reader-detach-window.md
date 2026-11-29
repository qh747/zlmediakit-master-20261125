# 08: 核销：解绑后旧读回调窗口不成立

**What to build:** 留档核销，不改代码。评审报告"发现 5"称：解绑后 reader 延迟析构的窗口内，旧 readCB 会重新 claim track 并把旧源的包转发进空座位。核实结论：**不成立**。ZLToolKit 环形缓存派发器对每个 reader 只持弱引用（`_reader_map` 存 `weak_ptr`，派发时 `lock()` 失败即跳过并清除条目），`video_reader.reset()` 一执行引用计数即归零，此前入队的 write 任务再执行时锁不到旧 reader，旧回调没有任何触发机会；被延迟的只是对象内存释放，不影响回调派发。

**Blocked by:** None (can start immediately)

**Status:** wontfix

- [ ] 核销论据记录在本票（见下方证据），一句话可查，防止同一"缺陷"被重复报告
- [ ] 不产生代码改动

## 证据

`3rdpart/ZLToolKit/src/Util/RingBuffer.h`：`_RingReaderDispatcher::write` 对每个条目走 `it->second.lock()`（弱引用，锁失败即 erase 跳过）；`attach` 里 `_reader_map[reader.get()] = reader` 存入的就是 `weak_ptr`；reader 的自定义 deleter 只是把 `delete ptr` 推迟到 poller 任务（延迟内存释放，不延迟回调派发）。

## Comments
