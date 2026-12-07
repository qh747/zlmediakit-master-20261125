# 房间语义归信令服务，媒体面不知道房间存在

Room、Seat、Layout 三者的状态全部由一个独立的 Go **Signaling Service** 进程持有，进程内
存在、进程内销毁。ZLMediaKit 侧不记录任何房间信息：`WebRtcSfuTransport` 只知道「这条
`mid` 该从哪颗 `MediaSource` 取流」，不知道自己在会议室里。两侧之间只有三条 HTTP 接口和
五个 hook。
## 为什么不是「让 ZLMediaKit 也懂房间」

看起来更省事的做法是在 C++ 里也维护一张房间表，省掉 Go 侧的成员表，也让 `leave` 不必
两次往返。否决的理由是**状态归属**问题，不是性能：

- 座位是人赋予的语义（谁在哪个座位、谁占着谁的号），只有业务层知道。放进 `libwebrtc`
  里就等于让媒体库带一份业务状态，任何业务规则变化都要改 C++ 并重新编译。
- 媒体面本来就有一份自己的真相源：`MediaSource` 全局表。房间表若也放在 C++，就有两份
  需要互相推导的状态，而 ADR-0003 已经证明「媒体面自己维护一份注册表」正是上一版
    20|  的错。
- 进程内状态天然随进程消失。媒体面重启时不需要任何清理逻辑就能到达一致状态，
  代价只是信令服务要处理一次 `on_server_started`。

## Considered Options

- **房间表放 C++，Go 只做 WS 前端**：状态归属错位，业务规则改动要动媒体库，否决。
- **房间表放 Redis / 外部存储，双进程共享**：本期单实例、单房间生命周期以分钟计，
  引入外部依赖换不到任何东西；9 人上限下也没有跨实例级联的需求（ADR-0001），否决。
- **媒体面暴露一个查询接口让 Go 反查房间**：Go 本来就持有全部成员，反查是自找的一次
    30|  网络往返和一份可能过期的缓存，否决。

## Consequences

- 绑定、解绑、接管都是 Go **推**给 ZLMediaKit 的整表声明（`webrtc_sfu_bind`），
  ZLMediaKit 不回推座位变化。媒体面因此没有「座位变了要通知谁」这个概念，也就不需要
  回调机制。
- **每个 hook 事件只能配一个 URL**（`GET_CONFIG(string, ...)` 读单值）。Go 独占
  `on_publish`、`on_stream_changed`、`on_sfu_bind`、`on_server_started`、
  `on_server_keepalive` 五个事件。部署时若已有服务占用其中一个，本方案不能直接叠加，
    40|  而必须由那一方转发——本期不做转发代理，这是已知的部署限制而非缺陷。
- 状态在 Go 侧，所以**进程崩溃 = 全部会议解散**。媒体面要么被 `on_server_started`
  清空，要么带着无人认领的 transport 运行。后者在 Go 重启后由
  `on_server_keepalive` 与房间表为空共同收敛：新进程的房间表本来就是空的，旧
  transport 会因为无人再发 `webrtc_sfu_bind` 而停在最后一次声明的源上，直到成员重连
  触发 takeover 删掉它。
- 「Go 侧崩溃后旧 transport 仍占着 `MediaSource` 的所有权」有个直接后果：同一个
  `userId` 立刻重连会拿到 `already publishing`（ADR-0003 里 `push_plugin` 的 `_owned`
  分支）。takeover 先 DELETE 再协商正是为此，重试上界 2 秒也是为此。
