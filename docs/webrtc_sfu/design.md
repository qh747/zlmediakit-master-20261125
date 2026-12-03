# 单 Transport WebRTC SFU 视频会议设计方案

状态：已评审。本文只描述设计，不含实现。评审决策已并入正文，汇总见 §13。

## 1. 目标

在一个 ZLMediaKit 实例上支持最多 9 人的 WebRTC 视频会议。每个参会者与服务器之间只建立一条 `RTCPeerConnection`。上行（自己的一路音视频）与全部下行（看其他人）复用在同一条连接上，入会后不再重新协商 SDP。

改动分三层，各自职责单一：

- 媒体面在 ZLMediaKit C++ 侧，只新增文件，另有两处夹点改动。
- 信令面在 `golang/webrtc_sfu`，负责房间、座位、人数上限与 SDP 转发。
- 前端在 `www/webrtc_sfu/`，用原生 `RTCPeerConnection`。

非目标：MCU 混流、跨实例级联、录制、屏幕共享、移动端。

## 2. 调研结论

开工前有五条事实需要先确认。三条修正了此前的假设。

### 2.1 预留 m-line 是前端的事，ZLMediaKit 不会补

`video_mline_count` 与 `audio_mline_count` 只在 `createOffer` 里被读取，全仓库没有赋值点，恒为 1。

```1702:1712:webrtc/Sdp.cpp
    if (video.direction != RtpDirection::sendonly || _rtsp_video_plan)  {
        // 支持单PeerConnection多条同类型mline(如视频会议预留接收mline)
        for (int i = 0; i < (std::max)(1, video_mline_count); ++i) {
            createMediaOfferEach(ret, TrackVideo, index++);
        }
    }
```

answer 逐条镜像 offer，不补齐 m-line。

```1638:1639:webrtc/Sdp.cpp
    for (auto &m : offer.media) {
        matchMedia(ret, m);
```

结论：全部下行 m-line（每座位一对）由浏览器在 offer 里直接写出。ZLMediaKit 只负责逐条应答，并在 answer 里为每条可发送的 m-line 生成独立 SSRC（`webrtc/WebRtcTransport.cpp:1060-1088`，按 `mline_index * 4` 错开）。

### 2.2 混合方向无需改配置

基类默认方向就是 `sendrecv`。

```692:692:webrtc/WebRtcTransport.cpp
    configure.setDefaultSetting(_ice_agent->getUfrag(), _ice_agent->getPassword(), RtpDirection::sendrecv, fingerprint);
```

`matchDirection` 逐条应答（`webrtc/Sdp.cpp:1654-1679`）。offer 里的 `sendonly` 上行在 answer 里变成 `recvonly`，offer 里的 `recvonly` 下行在 answer 里变成 `sendonly`。同一类型下 8 条下行加 1 条上行（audio、video 各一份）可以共存于一条连接，不需要任何方向配置。

### 2.3 换源机制写完了，但零调用点

```
clearSendRtpMap        定义 webrtc/WebRtcTransport.cpp:1751   调用点 0
getSendTrackInfoList   定义 webrtc/WebRtcTransport.cpp:1765   调用点 0
bind_mid 参数          声明 webrtc/WebRtcTransport.h:441       调用方 0
```

`RtpSwitchCorrector` 的算法完整可用（`webrtc/WebRtcTransport.h:294-359`）：切换信号后，下一个包到达时用「上次输出值 + 1（seq）」与「上次输出值 + 一帧间隔（ts）」重算固定偏移，使换源对接收端的 jitter buffer 不可见。缺的只是调用方。本方案要接的就是这三处。

### 2.4 SDP 大小是真实约束

`[http] maxReqSize` 默认 40960（`src/Common/config.cpp:208`）。超过它的 body 走 `onRecvUnlimitedContent`，基类默认实现直接断开连接，且全仓库无任何覆盖。

```83:89:src/Http/HttpSession.h
    virtual void onRecvUnlimitedContent(const Parser &header,
                                        const char *data,
                                        size_t len,
                                        size_t totalSize,
                                        size_t recvedSize){
        shutdown(toolkit::SockException(toolkit::Err_shutdown,"http post content is too huge,default closed"));
    }
```

按 `webrtc/offer.sdp` 实测：session 级 118 字节，一条 audio m-line 1371 字节，一条 video m-line 3974 字节。每人 offer 共 `2 * max_peers` 条 m-line（上行 audio+video 两条，下行每个他人座位一对），9 人满员时 9 条 audio 加 9 条 video 约 48 KB，远超 40960 上限。

满员实测复核（票 10，Chromium 1.65 headless）：9 人 offer 共 **19 条 m-line** —— 18 条 media 加 1 条 `application`（聊天 datachannel，见 6.3），后者不计入上面的 48 KB 估算但在实际 SDP 里存在。同一浏览器实例下该 offer 为 **33128 字节**，明显小于 48 KB。差额来自 ICE 候选：沙箱内 UDP 不可绑，`iceGatheringState` 停在 `gathering`、`a=candidate:` 行数为 0。真机上 18 条 media m-line 各带 host 候选（每行约 110 字节）与 server-reflexive 候选，约再涨数 KB，落点应高于 33 KB、低于 48 KB。

这不改变结论：131072 对实测 33 KB 有 4 倍余量、对估算 48 KB 有 2.7 倍；40960 对实测只剩 7.8 KB，真机上必然更紧。取 131072 的依据仍是「不得贴着上限」。

这是必须处理的约束，不是理论风险。处理方式见 6.4 与 10.2。

### 2.5 Go 侧无现成骨架

`golang/` 只有两个文件，`golang/zlmediakit/mk_common.go` 与 `golang/tester/mk_common_test.go`，没有 `go.mod`。信令服务等于从零建模块。

### 2.6 其他已确认事实

| 事实 | 依据 |
| --- | --- |
| 新增 `.cpp` / `.h` 不需要改构建 | `webrtc/CMakeLists.txt:55-57` 用 `file(GLOB ...)` |
| `www/` 直接静态托管 | `[http] rootPath=./www`，见 `src/Common/config.cpp:215` |
| 能按 id 拿到 transport 实例 | `WebRtcTransportManager::getItem`，见 `webrtc/WebRtcTransport.cpp:2002` |
| `/index/api/webrtc` 无鉴权 | `server/WebApi.cpp:2210` 起，无 `CHECK_SECRET` |
| NACK 按 m-line 隔离 | `NackList nack_list` 是 `MediaTrack` 成员，见 `webrtc/WebRtcTransport.h:375` |
| TWCC 整个 transport 一份 | `TwccContext _twcc_ctx` 是 `WebRtcTransportImp` 成员，见 `webrtc/WebRtcTransport.h:510` |
| `app` 字段无合法性校验 | `MediaTuple` 自由字段，可作为房间 ID |
| 推流落点是 `RtspMediaSourceImp` | `push_plugin`，见 `webrtc/WebRtcTransport.cpp:2071-2122` |
| `app` 与 `stream` 已是必填参数 | `WebRtcArgsImp::getUrl` 里 `CHECK_ARGS("app", "stream")`，见 `server/WebApi.h:374` |

## 3. 域模型

术语写入 `GLOSSARY.md`，本节是设计期定义。

| 术语 | 定义 |
| --- | --- |
| Room | 一场会议。由 Go 信令服务持有，`roomId` 同时用作 `MediaTuple.app`。最后一人离开即销毁。 |
| Seat | 一个下行参会者槽位：一对 m-line（video + audio），由一对 `mid` 标识。房间共 `max_peers` 个，编号 1 到 `max_peers`。座位不绑人。人走后座位腾空，可被新参会者复用。换人是给这一对 `MediaTrack` 换绑同一颗 `MediaSource`，原子生效。 |
| Uplink | 参会者自己的一对 m-line（audio + video），把本人流推给服务器。Uplink 不是 Seat。 |
| Layout | 一次入会时确定的整张 m-line 表：本人 Uplink 加不属于自己的下行 Seat（`max_peers - 1` 个），`mid` 分配一次定死，会中不变。由 Go 分配并下发前端。 |
| Occupant | 当前占据某个 Seat 的参会者。 |
| Member | 一个参会者。有 `userId`、`roomId`、`transportId` 与当前占用的 Seat。 |

座位与参会者是两套编号：座位是 m-line 对的槽位位置，参会者是业务身份。把两者绑死会让「a 退出后 z 补位」退化成「曾入会人数上限」。方案选择「固定座位数、座位可换人」，它是另两种方案的超集，且正好复用 2.3 里已写好的换源能力。

## 4. 总体架构

```mermaid
flowchart TB
    subgraph browser [Browser]
        PC["RTCPeerConnection x1<br/>offer: 2 sendonly + 2(N-1) recvonly"]
        UI["www/webrtc_sfu<br/>video tiles"]
    end

    subgraph go [golang/webrtc_sfu]
        WS["WebSocket /ws"]
        Room["Room registry<br/>Seat allocation<br/>maxPeers guard"]
        ZlmCli["ZLMediaKit HTTP client"]
    end

    subgraph zlm [ZLMediaKit]
        SfuApi["POST /index/api/webrtc<br/>type=sfu"]
        BindApi["POST /index/api/webrtc_sfu_bind"]
        InfoApi["POST /index/api/webrtc_sfu_info"]
        TR["WebRtcSfuTransport<br/>extends WebRtcTransportImp"]
        Src["RtspMediaSource<br/>app=roomId stream=userId"]
    end

    UI <-->|"join / leave / offer / answer / seat_update"| WS
    WS --> Room
    Room --> ZlmCli
    PC <-->|"single ICE + DTLS + SRTP"| TR
    ZlmCli -->|"offer in, answer out"| SfuApi
    ZlmCli -->|"seat table"| BindApi
    ZlmCli -->|"echo current binding"| InfoApi
    SfuApi --> TR
    BindApi --> TR
    InfoApi --> TR
    TR -->|"attach ring per occupied seat"| Src
    PC -->|"publish own a/v"| Src
```

信令面与媒体面之间只有三条 HTTP 调用。媒体面不知道自己在一个会议室里，它只知道「这条 m-line 该从哪颗源取流」。房间语义全部留在 Go。

## 5. 信令交互流程

### 5.1 入会

```mermaid
sequenceDiagram
    participant B as Browser
    participant G as Go signaling
    participant Z as ZLMediaKit

    B->>G: WS connect
    B->>G: join {roomId, userId}
    alt maxPeers full or invalid
        G-->>B: join_reject {code, reason}
    else accepted
        G->>G: allocate seat -> Layout
        G-->>B: join_accept {layout, iceServers}
        B->>B: createOffer 依据 layout
        B->>G: offer {sdp}
        G->>Z: POST /index/api/webrtc?type=sfu&app=roomId&stream=userId
        Z-->>G: {sdp, id, type:"answer"}
        loop 新入会者 B 与每个既有参会者
            G->>Z: POST /index/api/webrtc_sfu_bind?id=<该参会者 transport>&seats=[full table]
            Z-->>G: {code:0}
        end
        G-->>B: answer {sdp, transport_id}
        B->>B: setRemoteDescription
        Note over B,Z: ICE + DTLS + SRTP 建立，此后再不协商
        G-->>B: seat_update {occupied seats}
        Note over B: 各 mid 的远端 track 开始有包
    end
```

`join_accept` 先于 `offer` 下发，因为前端必须知道要写几条 m-line、每条是收还是发、用哪个 `mid`。它不带 `transport_id`：transport 要等 offer 到达媒体面才创建，id 由 `/index/api/webrtc` 的响应带回（见 6.4），随 `answer` 一起下发。

绑定在 `answer` 下发之前完成。绑定接口要用 transport id，而 id 在 offer 的协商响应里已经拿到。提前绑定是安全的：绑定按 `mid` 索引，媒体面在 DTLS 完成前不挂 reader，绑定失败时客户端拿不到 answer，而不是拿到 answer 后连着一个只生效了一半的座位表。入会者自己的绑定与既有参会者的重绑都在这一刻完成，因此新人入会会让房间里所有人各自收到一次 `seat_update` 与一次整表绑定。

### 5.2 有人进出

```mermaid
sequenceDiagram
    participant A as Browser A
    participant G as Go signaling
    participant Z as ZLMediaKit
    participant C as Browser C
    participant D as Browser D

    A->>G: leave
    G->>Z: DELETE /index/api/delete_webrtc?id&token
    G->>G: free A's seat, keep mid
    G-->>C: seat_update {seat of A now empty}
    Note over C: C 停掉对应 video 元素，不重新协商

    D->>G: join {roomId, userId}
    G->>G: allocate A's freed seat to D
    G->>Z: POST /index/api/webrtc?type=sfu&app=roomId&stream=D
    Z-->>G: answer with layout mids
    loop 每个既有参会者 C
        G->>Z: POST /index/api/webrtc_sfu_bind?id=C&seats=[full table]
        Z->>Z: clearSendRtpMap + rebind, RtpSwitchCorrector.onSourceSwitch()
        G-->>C: seat_update {seat occupied by D}
    end
    Note over C: C 重新绑定同一 mid 的 srcObject，seq/ts 由服务端抹平
```

`delete_webrtc` 只接受 HTTP DELETE 方法，且需要 `token`（transport 的删除随机串）。`token` 在入会阶段由 `/index/api/webrtc?type=sfu` 的响应下发（见 6.4），Go 留存到成员离开为止。

关键点有三条。

座位换人时 `mid` 不变。`C` 的 `RTCPeerConnection` 不重新协商，只是同一 `mid` 的接收流换了一颗源。这正是 `RtpSwitchCorrector` 存在的理由。

绑定是每个参会者各自一份整表。新人入会要为房间里每个人各下发一次（含新人自己），不是只下发给一个人。9 人满员时一次入会触发 9 次绑定调用（新人自己加 8 位既有成员），每次带 8 条座位。整表声明的代价是调用次数随人数线性增长，换来的是每次调用幂等、Go 侧无需记录上次状态。

`D` 自己的 transport 也要绑定，内容是其他 8 人的座位表。绑定发生在 `answer` 下发之前，transport id 在 offer 的协商响应里已经拿到（见 6.4），安全性理由见 5.1。

### 5.3 协议报文

WebSocket 文本帧，JSON。字段名沿用 `webrtc/WebRtcSignalingMsg.h` 的命名习惯（`class`、`method`、`room_id`、`guest_id`、`sdp`、`transaction_id`），便于日后与既有信令统一。

客户端到服务端：

| method | 字段 | 说明 |
| --- | --- | --- |
| `join` | `room_id`, `user_id`, `token` | `room_id` 可省略，服务端生成；`token` 是房间口令，未配置口令的部署可省略 |
| `offer` | `sdp` | 首次协商的 offer |
| `leave` | 无 | 主动离开 |
| `ping` | 无 | 保活，30 秒一次 |

服务端到客户端：

| method | 字段 | 说明 |
| --- | --- | --- |
| `join_accept` | `room_id`, `user_id`, `layout`, `ice_servers` | `layout` 见 6.1；`transport_id` 随 `answer` 下发 |
| `join_reject` | `code`, `reason` | `code` 取值见 6.3 |
| `answer` | `sdp`, `transport_id` | 逐字节回传 ZLMediaKit 的 answer |
| `seat_update` | `seats` | 座位表变化，见 6.2 |
| `error` | `code`, `reason` | 非致命错误 |
| `pong` | 无 | 保活应答 |

`ice_servers` 复用 ZLMediaKit 已经下发的 STUN/TURN 配置来源（`webrtc/WebRtcSignalingSession.cpp:420-428` 是同一套逻辑），Go 侧读取同一份配置。

## 6. 接口参数

### 6.1 Layout 结构

下例是 `max_peers` 为 3、本人占 Seat 2 的 Layout：

```json
{
  "mids": [
    {"mid": "0", "kind": "uplink",   "seat_id": null, "type": "audio", "direction": "sendonly"},
    {"mid": "1", "kind": "uplink",   "seat_id": null, "type": "video", "direction": "sendonly"},
    {"mid": "2", "kind": "downlink", "seat_id": "1",  "type": "video", "direction": "recvonly"},
    {"mid": "3", "kind": "downlink", "seat_id": "1",  "type": "audio", "direction": "recvonly"},
    {"mid": "4", "kind": "downlink", "seat_id": "3",  "type": "video", "direction": "recvonly"},
    {"mid": "5", "kind": "downlink", "seat_id": "3",  "type": "audio", "direction": "recvonly"}
  ],
  "max_peers": 3
}
```

`mid` 用十进制字符串，与 `RtcMedia::mid` 一致。`kind` 区分上行与下行；`seat_id` 把一个 Seat 的 video/audio 一对 m-line 归为一组，Uplink 为 null。前端按顺序建 transceiver，`mid` 是浏览器分配的连续序号，**不编码座位号**，前端只按 `seat_id` 认座位。

Uplink 固定占前两条（audio、video）。房间共有 `max_peers` 个 Seat，编号 1 到 `max_peers`；其余 Seat 按 `seat_id` 升序、跳过本人，每对先 video 后 audio 依次编号。每个成员的 Layout 是本人 Uplink 加上不属于自己的 `max_peers - 1` 个 Seat；上例本人占 Seat 2，offer 的 `mid` 是 0、1、2、3、4、5，连续无洞。总 m-line 数为 `2 * max_peers`（上行 2 条加下行 `2 * (max_peers - 1)` 条）。

**为什么不再用「每座位固定 Slot」。** `mid` 必须连续：浏览器的 `RTCRtpTransceiver.mid` 只读，`createOffer()` 按 transceiver 创建顺序分配 `0, 1, 2…`，要写出稀疏 `mid` 只能改 SDP 文本，那是规范禁止的 munging，Chrome 正在逐步禁用。因此本人座位不再由「缺失的 `mid` 对」推出，而是 `1..max_peers` 中**唯一没有被任何 `seat_id` 命名的那个**。见 ADR 0005。

### 6.2 seat_update 结构

```json
{
  "seats": [
    {"seat_id": "1", "user_id": "alice", "stream": "alice"},
    {"seat_id": "2", "user_id": "bob",   "stream": "bob"},
    {"seat_id": "3", "user_id": null,    "stream": null}
  ]
}
```

`user_id` 为 null 表示座位空置。`stream` 是该座位当前绑定的 `MediaTuple.stream`，仅用于诊断与排障。前端不据此另行拉流，媒体由服务端在同一条 transport 的该座位一对 `mid` 上推送。

`seats` 是整房快照：覆盖编号 1 到 `max_peers` 的全部 Seat，不是增量。

前端只用 `user_id` 决定是否渲染 video 元素与是否显示占位。

### 6.3 错误码

| code | 含义 |
| --- | --- |
| `ROOM_FULL` | 已达 `maxPeers`，拒绝入会 |
| `BAD_LAYOUT` | offer 的 m-line 数与 layout 不符，或 `mid` 集合不匹配 |
| `BAD_DIRECTION` | 某条 m-line 的 direction 与 layout 不符 |
| `ZLM_ERROR` | 转发给 ZLMediaKit 失败，带上游返回的 `msg` |
| `INVALID_ARGUMENT` | join 报文格式非法。这一条不在此表初稿里，是实现时补的 |
| `AUTH_FAILED` | `join` 的 `token` 与部署口令不符。口令缺失与口令错误返回同一个码与同一条文案，不区分 |

初稿还列过两个码，实现后它们**不可达**，因此不在此表内：

- `ROOM_NOT_FOUND`：房间销毁后没有任何回包路径会带上它。房间销毁的语义是连接已被关闭，
  而不是收到一条错误码。
- `DUPLICATE_USER`：`signaling.go` 的 join 流程先做 `IsMember` 检查并走 takeover，
  所以"用户已在房间里"永远进不到 `room.joinLocked` 的那个分支。该分支保留作为防御，
  但服务端不会发出这个码。前端 `rejectText` 里对应的文案也因此永不显示。

`AUTH_FAILED` 的校验发生在座位分配与 takeover 之前。放在 takeover 之后等于没校验：
takeover 只凭 `user_id` 就能顶掉在线成员的座位并关闭其连接，知道对方 `user_id` 的攻击者
可以绕过口令直接夺座。被拒的 `join` 不占用座位、不创建 transport、不产生媒体面请求。

按评审结论，超限与格式错一律拒接，不做静默降级。

### 6.4 ZLMediaKit 侧新增接口

**`POST /index/api/webrtc?type=sfu&app={roomId}&stream={userId}`**

复用既有 `/index/api/webrtc` 入口，只新增一个 `type`。请求体是裸 SDP offer，返回与现有 `type=play` 基本一致：

```json
{"code": 0, "sdp": "v=0\r\n...", "id": "<transport id>", "type": "answer", "token": "<delete token>"}
```

`app` 是房间 ID，`stream` 是参会者 ID。`WebRtcArgsImp::getUrl` 里 `app` 与 `stream` 已经是必填项，不需要改参数校验。`type=sfu` 的响应比现有 `type=play` 多一个 `token` 字段（transport 的删除随机串），供调用方后续 `DELETE /index/api/delete_webrtc` 使用；其余 `type` 的响应不变。

**`POST /index/api/webrtc_sfu_bind`**

请求体为 JSON。

```json
{
  "id": "<transport id from /index/api/webrtc>",
  "seats": [
    {"seat_id": "1", "video_mid": "2", "audio_mid": "3", "rtp_id": "alice", "stream": "alice"},
    {"seat_id": "3", "video_mid": "4", "audio_mid": "5", "rtp_id": null,    "stream": null}
  ]
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `id` | 是 | `/index/api/webrtc` 返回的 `id` |
| `seats[].seat_id` | 是 | 座位编号，同一 transport 内唯一，与 `layout` 的 `seat_id` 一致 |
| `seats[].video_mid` | 是 | 该 Seat 的 video m-line，必须是 answer 里存在的 `mid` |
| `seats[].audio_mid` | 是 | 该 Seat 的 audio m-line，同上 |
| `seats[].rtp_id` | 是 | 稳定的上游标识，取 `userId` 字符串便于诊断 |
| `seats[].stream` | 是 | `MediaTuple.stream`，`rtp_id` 为 null 时忽略。仅用于服务端定位源与写日志 |

响应：

```json
{"code": 0, "seats": [{"seat_id": "1", "rtp_id": "alice", "bound": true, "resolved": true, "stream": "alice"}]}
```

`bound` 表示声明生效（该座位有占用者），`resolved` 表示声明已解析到一颗实际存在的源。两者正交：成员断线后座位保留声明（`bound: true`）而清掉解析缓存（`resolved: false`）。绑定允许在成员首个 RTP 包之前下发，那时 `resolved` 就是 `false`。

语义是整表声明。未出现在 `seats` 里的已绑定座位视为空置，会被解绑并触发 `onSourceSwitch`。服务端把整表一次加锁比对后按差量应用，未变化的座位不受影响。该接口幂等，重复调用同一份表结果相同。取源失败不会让整次调用报错；拼错 `stream` 表现为该座位一直 `resolved: false`，排查靠回显里的 `stream`。

**`POST /index/api/webrtc_sfu_info`**

请求 `{"id": "..."}`，返回当前绑定情况。它包一层已存在的 `getSendTrackInfoList()`。

```json
{"code": 0, "seats": [{"seat_id": "1", "rtp_id": "alice", "bound": true, "resolved": true, "stream": "alice", "video": {"mid": "2", "ssrc": 65538, "packets": 1234}, "audio": {"mid": "3", "ssrc": 65539, "packets": 5678}}]}
```

用途是排障与幂等判断，不做业务逻辑。

三个新接口都不带 `CHECK_SECRET`，与既有 `/index/api/webrtc` 一致。理由见 10.1。

### 6.5 部署前提：五个 hook 必须配置

会议功能不是「编译好就能用」，它依赖 `conf/config.ini` 的 `[hook]` 里五个 URL。这些值在仓库里
落地为 `http://127.0.0.1:8080/...`（信令服务 `sigConf.ini` 的默认 `[http] addr` 是 `:8080`）。部署到别的地址时要一起改。

| 配置 | 作用 | 置空的后果 |
| --- | --- | --- |
| `on_publish` | 入会闸门（座位、口令、容量） | 任何人可创建 transport 并推流，校验被绕过 |
| `on_stream_changed` | 流的注册与注销，驱动 `resolved` 翻转 | **入会成功但一个远端窗格都不出现**，无任何报错 |
| `on_sfu_bind` | 座位表变更的鉴权 | 持有 transport id 的调用方可任意改写座位绑定 |
| `on_server_started` | 媒体面重启时清空陈旧房间 | 重启后房间与座位表停留在旧状态 |
| `on_server_keepalive` | 媒体面存活判定 | 媒体面已死仍接纳入会，失败在调用媒体面那一步 |

第二条是最坏的一类失败，实测确认：两个浏览器入会、四个 hook 全空时，第一个浏览器
`document.querySelectorAll('.tile[data-seat-id]')` 返回空数组 —— 房间里明明有第二个人，屏幕上
什么都没有，日志里也没有指向 hook 的一行。原因是 `resolved` 只在 `on_stream_changed` 里翻转，
没有该事件就永远是 `false`，而前端只在 `resolved` 为真时才渲染出画面（§9.2）。

对照组（同样两人入会，保留 hook）出现一个 `resolved: "false"` 的窗格，至少能看到「谁还没来」。
所以这两者的差别不是「画面快慢」，是「有没有」—— 置空时整个会议功能等于不存在。

`tests/integration/test_config_body_limit.py` 的三条断言守着这五个值（存在、端口是 8080、
路径与键名对应）。测试套件自己写 `config.ini`，所以它们守不住发布配置；这三条读的是真正
发布的 `conf/config.ini`。

## 7. ZLMediaKit C++ 内部实现

### 7.1 新增文件

| 文件 | 职责 |
| --- | --- |
| `webrtc/WebRtcSfuTransport.h` | 继承 `WebRtcTransportImp`，持有座位表 |
| `webrtc/WebRtcSfuTransport.cpp` | 座位绑定、源 attach、收流写入 |
| `webrtc/DatachannelRelay.h` | 会议 datachannel 的信封与令牌桶（纯逻辑，含单测） |
| `webrtc/DatachannelRelay.cpp` | 上述纯逻辑的实现 |
| `webrtc/WebRtcTransport.cpp` | 夹点：注册 `push_plugin<WebRtcSfuTransport>` 为 `type=sfu`（复用 `push_plugin` 模板，不再另写工厂文件） |

`file(GLOB ...)` 会自动纳入，构建文件不动。

`registerWebrtcPluginOnce` 是唯一注册入口。声明在 `webrtc/WebRtcTransport.cpp:2039`，由 `negotiateSdp` 在 `:2042` 调用，定义在 `:2238`。纯靠新增文件无法完成注册。

### 7.2 夹点改动

只有三处，都在既有函数内追加，不改变原行为。

**第一处**，`webrtc/WebRtcTransport.cpp` 的 `registerWebrtcPluginOnce` 内加一行注册：

```cpp
WebRtcPluginManager::Instance().registerPlugin("sfu", push_plugin<WebRtcSfuTransport>);
```

`push_plugin` 模板就是 7.5 说的那套（`kBroadcastMediaPublish` 鉴权、断连续推认领、`RtspMediaSourceImp` 创建），`WebRtcSfuTransport::create` 与 `WebRtcPusher::create` 同签名即可直接复用，不再另写 `sfu_plugin` 工厂文件。这是唯一注册入口，因此无法纯靠新增文件完成。

**第二处**，`server/WebApi.cpp` 的 `#ifdef ENABLE_WEBRTC` 段内新增两个 `api_regist`。

**第三处**，`server/WebApi.cpp` 的 `/index/api/webrtc` 处理器在 `type == "sfu"` 时给响应追加 `token` 字段（见 6.4），其余 `type` 不动。

### 7.3 座位表的数据结构

座位表是 `seat_id` 到一颗源与其一对 `mid` 的有序映射。用 `std::map<std::string, SeatBinding>` 而不是遍历 `_ssrc_to_track_send` 线性匹配，因为换源与解绑都需要按座位直接定位。

```cpp
struct SeatBinding {
    std::string rtp_id;               // 声明：上游标识，userId
    std::string video_mid, audio_mid; // 声明：该座位一对 m-line
    std::string stream;               // 声明：要读的 MediaTuple.stream
    std::weak_ptr<RtspMediaSource> source; // 解析结果缓存，空表示尚未解析
    RtspMediaSource::RingType::RingReader::Ptr video_reader, audio_reader;
};
std::map<std::string /*seat_id*/, SeatBinding> _seats;
```

座位拆成两个正交状态：**Seat Declaration**（`rtp_id` + `stream` + 一对 mid，要读什么）
与 **Seat Resolution**（解析到的那颗 `RtspMediaSource`）。回显里 `bound` 报前者，
`resolved` 报后者。理由见 `docs/adr/0003-sfu-seat-source-resolution.md`。

`source` 刻意是弱引用：座位不能给一颗已注销的源续命，否则解复用模式下重连的发布者会
查到旧对象而被判 `already publishing`。`stream` 与 `source` 分离，是因为源可能还没注册，
而座位必须照样绑定成功。

### 7.4 绑定流程

接口语义是整表声明，实现按差量应用。声明整表让调用方只描述目标状态，不需要知道当前状态，因此天然幂等。按差量应用是因为 `clearSendRtpMap()` 会给所有座位都置换源信号，未变化的座位也会重算偏移，等于凭空插入一次 seq/ts 跳变。

`bindSeats` 按以下顺序处理。

1. 持锁，把传入的表按 `seat_id` 与当前 `_seats` 做三路比较，得到新增、变化、未变、需解绑四类 `seat_id`。未变的座位不动，直接跳过后续步骤。
2. 校验声明：`rtp_id` 非空时 `stream` 必填。**不校验源是否存在，也不因取源失败而整次调用报错**——源可能还没注册（成员尚未发出首个 RTP 包），绑定必须照样生效，由第 6 步在源注册后补解析。差量比较只看声明，不看源：把源纳入比较会让一次源注销看起来像整表都变了，逐座位重打 `source_switch`。
3. 持锁，对新增与变化的 `seat_id` 各自单独发换源信号：清该座位一对 `MediaTrack` 的 `rtp_id`，各自调 `switch_corrector.onSourceSwitch()`，然后断开旧 reader，打一条 `[seat=N] source_switch` 日志。注意这里不调 `clearSendRtpMap()`，它对全表生效，粒度不对。
4. 对新增与变化的 `seat_id` 写 `rtp_id` / `stream`，按 `(vhost, app, stream)` 查一次 `MediaSource` 全局表，查到了就对 video/audio `Track` 各自 `attach(getPoller(), true)` 并设 `setReadCB`；查不到则留空，等第 6 步。回调里调 `onSendRtp(rtp, flush, false, track, nullptr, &rtp_id, &mid)`，显式传 `track` 与 `bind_mid`。源缺少某类型 `Track` 时，对应 `mid` 保持空置。
5. 对需解绑的 `seat_id`，断开两个 reader，清 `rtp_id` 与 `stream`，两个 `MediaTrack` 各自 `onSourceSwitch()`。m-line 保持 `sendonly`，只是不再有包。
6. 监听 `kBroadcastMediaChanged`，按 tuple 对账：`app` 与房间不同则忽略；注册事件把声明匹配、尚未解析或无 ring 的座位重新解析并补挂（解析到不同实例时按一次换源处理，因为新实例的 seq/ts 重新编号）；注销事件断开 reader 并清 `source`，**保留** `rtp_id` / `stream` / mids。回调只按值拷出 tuple 与事件类型，不得携带 `sender` 引用——注销事件在 `~MediaSource` 中发出，那时 `shared_from_this()` 会抛 `bad_weak_ptr`。

第 4 步的显式传参是关键。既有 `onSendRtp` 的自动挑 track 逻辑（`webrtc/WebRtcTransport.cpp:1794-1821`）按「同类型且 `rtp_id` 为空」挑第一个，多人场景下会挑错座位。显式传 `track` 绕过这段逻辑。

**按 tuple 查全局表，而不是自建注册表。** 同一 `(vhost, app, stream)` 在 `[rtsp] directProxy=0`（解复用）时由 muxer 内另一颗 `RtspMediaSource` 承载媒体，`directProxy=1` 时由 push 的 `RtspMediaSourceImp` 自身承载。缓存源对象身份只有一种模式成立；查全局表两种都成立。详见 ADR 0003。

`clearSendRtpMap()` 仍然是收尾手段，只在 transport 关闭或房间清空时调用一次。它原本零调用点，本设计把它用在「整条连接的最后一次解绑」，而不是每次换人。

对比一下整表替换与差量应用在 9 人场景下的开销。新人入会要对 8 个既有 transport 各下发一次表。整表替换会让每个 transport 的 8 个座位、16 条 `MediaTrack` 全部重算偏移，共 128 次；按差量应用只动 1 个座位、2 条 `MediaTrack`，共 16 次。调用次数相同，被扰动的 `MediaTrack` 数差 8 倍。

### 7.5 上行

上行不需要换源，参会者自己一路，生命周期跟随 transport。`onRecvRtp` 覆写后写入自己的 `RtspMediaSource`：

```cpp
void WebRtcSfuTransport::onRecvRtp(MediaTrack &track, const std::string &rid, RtpPacket::Ptr rtp) {
    // 上行一律写自己的源，下行不进入这里
    _uplink_src->onWrite(std::move(rtp), false);
}
```

`_uplink_src` 由 `sfu_plugin` 用 `RtspMediaSourceImp` 创建并持有 ownership，与 `push_plugin` 的做法一致（含 `kBroadcastMediaPublish` 推流鉴权与断连续推认领，`webrtc/WebRtcTransport.cpp:2071-2129`）。transport 销毁时按 `WebRtcPusher::onDestory` 的方式延迟注销（`webrtc/WebRtcPusher.cpp:137-143`），允许重连续推。

评审确认上行也走 `RtspMediaSource`，理由是复用既有 ownership 与延迟注销逻辑，代价是多一次 ring 中转。这条选择让上行与 `push` 链路完全同构，因此 `WebRtcPusher` 的既有行为可以原样参考，不需要新写生命周期管理。

### 7.6 为什么不需要改 onRtcConfigure

基类已经是 `sendrecv`（见 2.2）。`WebRtcSfuTransport` 不覆写方向配置，answer 自然把 offer 每种类型 8 条下行 `recvonly` 应答成 `sendonly`、1 条上行 `sendonly` 应答成 `recvonly`。

需要覆写 `onRtcConfigure` 的只有一点：`configure.video_mline_count` 与 `audio_mline_count` 对 answer 无影响，不必设。若日后要支持服务端主动生成 offer（例如服务端发起重协商），才需要设置这两个字段。

### 7.6.1 会议 datachannel 中继

基类 `WebRtcTransport::OnSctpAssociationMessageReceived` 做的是 `datachannel_echo` 回显
（`webrtc/WebRtcTransport.cpp:585`）：把收到的帧原样发回自己。会议里这既无意义——发送方会
把自己发的话当成别人的收一遍——又没有任何跨连接能力。`WebRtcSfuTransport` 覆写它且**不调用
基类实现**，因此回显对本 transport 不再生效。

**分发用既有的 RingBuffer 广播，不建房间成员表。** 房间的每一路流各有一颗 ring，其 reader
集合就是「谁在看这一路」——也就是会议里除自己外的人。因此：

| 方向 | 做法 |
| --- | --- |
| 发送 | 对自己那颗 `_uplink_src` 调 `broadcastMessage`，房间里其他成员的座位 reader 就会收到 |
| 接收 | 一个座位只让一个活着的 reader 挂 `setMessageCB`；两条轨的 `setReadCB` 照旧各管各的 |

`RingBuffer::sendMessage` 会遍历每个 poller 上的每个 reader
（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:406`），而 `_RingStorage` 用 `weak_ptr` 管理
reader 并自动清理死条目。所以「谁在房间里」「成员断开后不再投递」这两件事**已经实现了**，
本次不需要重复造。`WebRtcTalk.cpp:116` 与 `WebRtcPlayer.cpp:258` 用的是同一套。

这条遍历也是聊天只装一个回调的原因。一个座位的视频 reader 和音频 reader 挂在同一颗
ring 上，`sendMessage` 会调用每一个 reader 的 `onMessage`。两条都装 `setMessageCB`
时，同一条聊天或状态自报会被 `sendDatachannel` 两次，其他客户端的列表里就出现重复的
两行。所以中继只装在该座位当前活着的一个 reader 上：先挂上的拿走，后补挂的另一条轨
不再装；没装回调的 reader 保持默认的空 `onMessage`。两条 reader 都被拆掉（离座、源注销、
换源）时清掉这个标记，否则下一次挂上时会以为中继还在、谁也不装，聊天会停。没有 reader
的座位不投递。一个远端成员在别人的 Layout 里只占一个座位，所以每个其他客户端看到一行。

用 `broadcastMessage` 前**必须先判 `getRing()` 非空**。`RtspMediaSource::broadcastMessage`
是 `assert(_ring)`，而 ZLM 的 `assert` 是抛 `AssertFailedException` 的宏，release 下也生效；
`_ring` 又只在首个 RTP 包到达时才创建（`RtspMediaSourceImp::onWrite`）。实测确认：ring 为空
时直接调用会让进程以 exit 134 终止。所以「不发媒体只发文字」的客户端会命中这条路径，此时记
一行日志并丢弃——没有上行流，本来就没人能收到。

**这条约束的边界要说清，因为它不只影响"故意不发媒体"的人：**

1. 任何客户端在**首个 RTP 包到达之前**发聊天，都会被丢掉。窗口通常在毫秒级（入会即开始推流），
   实践上不可感知，但它是真实存在的时序窗口，不是零。
2. **「只听模式」的用户永久发不出聊天。** 前端 `captureLocalMedia` 的降级链是
   audio+video → audio → video → 全失败。只有全失败时 `media.stream` 为 null，两条上行
   transceiver（`sendonly`，无 track）永不产生 RTP 包，ring 永不创建，该用户此后发出的每一条
   聊天都在服务端被丢弃。他看得到别人的消息，自己的发不出去，而且没有任何提示。

第 2 条的代价与修法都要看清再决定：修它需要一条不依赖 ring 的投递路径，也就是自建房间成员表，
而本设计正是为了避开成员表才用 ring 广播（见本节开头）。用户侧的最小代价修法是**在无流时禁用
聊天输入并说明原因**，让"发不出去"变成可见状态而不是静默丢弃。

**已按后者修（2026-12-02）。** 前端 `client.js` 在入会时把「有没有任何上行 track」闩到
`session.chatBlocked`，为真时禁用输入框与发送按钮，并在 composer 上方写明「未取得麦克风或
摄像头（也没有任何媒体在上行），本局无法发送消息。对面的消息仍可正常接收。」`sendChat` 自己
也再判一次，防止绕过 UI 的调用把消息静默丢掉。

为什么闩定在入会而不是每次发送时重算：用户入会时拿到过 track 就已经让服务端建好了 ring，
随后关摄像头（`videoTrack` 置 null，走 `track.stop()`）或静音都不销毁它，聊天照常能发。
按"此刻有没有 track"重算会把「关了摄像头」误判成「发不了聊天」。

第 1 条的毫秒级窗口未处理：修它同样需要成员表，而窗口在入会即推流的常态下不可感知。

信封规则直接写在 `WebRtcSfuTransport::OnSctpAssociationMessageReceived` 里，用项目已有的
jsoncpp 解析与序列化。转发前后各做一次编码是有必要的：**「盖发送人」这一步要求重新序列化**，
原样转发字节就等于把客户端自带的 `from` 送给别人：

| 项 | 规则 | 理由 |
| --- | --- | --- |
| 发送人 | `_media_info.stream`，即 `user_id` | 客户端自带的 `from` 完全不读，无法伪造 |
| 信封 | `{"kind":"chat","text":...}` 或 `{"kind":"state","audio_muted":...,"video_muted":...}` | 聊天与状态自报都是「小、低频」，共用一条通道 |
| 未知 kind / 字段类型不符 | 丢弃并记一行日志 | 不做限流：SCTP 与 TLS 已在数据链路层承担滥用压力 |

`setMessageCB` 的投递发生在目标 transport 的 poller 线程上（`RingBuffer` 按 poller 派发），
因此回调里直接调 `sendDatachannel` 是安全的，不需要再切线程。

### 7.7 已知缺陷与规避

`webrtc/WebRtcTransport.cpp:940` 的注释写「匹配失败时回退按类型匹配」，实际 `CHECK(m_offer, ...)` 直接抛异常。

```936:941:webrtc/WebRtcTransport.cpp
    for (auto &m_answer : _answer_sdp->media) {
        if (m_answer.type == TrackApplication) {
            continue;
        }
        // 多mline场景按mid精确匹配offer/answer mline，匹配失败时回退按类型匹配(单mline兼容)
        auto m_offer = _offer_sdp->getMediaByMid(m_answer.mid);
        CHECK(m_offer, "got mline from offer sdp failed");
```

规避方式：`layout` 的 `mid` 由 Go 生成、前端原样填充，因此 offer 与 answer 的 `mid` 必然一致。不改这段代码。若日后有人手工构造 offer，会在这里看到异常而不是静默错位，可接受。

## 8. Go 信令服务

### 8.1 模块结构

Go 的一个目录就是一个包，所以分层靠目录边界落地，不靠文件名约定。依赖是单向的：
`config` / `logger` / `protocol` / `layout` 是叶子，`room` 依赖 `media` 与自己，`sfu` 是唯一的组合根。

```
golang/webrtc_sfu/
├── go.mod
├── main.go                 启动与配置加载（薄，只调 config.ParseConfig、logger.Init 与 sfu.Serve）
├── conf/
│   └── sigConf.ini         配置模板。运行时读的是可执行文件旁边的那份
├── internal/
│   ├── config/             sigConf.ini 解析与校验（座位数 2 到 9、证书、日志）
│   ├── logger/             控制台与 log/sfu 切片
│   ├── protocol/           wire 契约：method 常量、ErrCode*、消息结构体
│   ├── layout/             固定 Layout 构造（Build）、mid 描述与方向/类型常量
│   ├── sdp/                m= 行解析（Parse）与结构检查（Lint）
│   ├── media/              媒体面 HTTP 客户端：Negotiate / Bind / DeleteTransport
│   ├── room/               Room 注册表、Seat 分配、座位表、发布门禁
│   ├── sfu/                组合根：WebSocket 会话、join/leave/takeover 事务、hooks、outbox
│   ├── fakeplane/          测试用媒体面 HTTP 假实现（不被生产代码导入）
│   └── testkit/            跨包共享的测试构件：Layout 探针、SDP 构造器
└── test/
    └── e2e/                黑盒端到端用例，只经 sfu.NewHandler 与真实 MediaServer 交互
```

两条边界值得记住：

- **单元测试留在所属包的目录里**，因为 Go 的白盒测试必须与被测代码同包。硬要搬到单独目录，就得把内部状态全部导出，代价远大于收益。只有跨包共享的构件才上提到 `testkit`。
- **`test/e2e` 是唯一的外部包**，它只能看见 `internal/*` 的导出符号。这一约束是有意的：E2E 断言的是 wire 协议，不是实现细节。

唯一外部依赖是 `github.com/gorilla/websocket`。其余用标准库。

### 8.2 并发与所有权

房间注册表是 `map[string]*Room` 加一把 `sync.Mutex`。每个 `Room` 自带一把锁，房间之间不共享。

三条需要隔离的共享状态：座位表、成员表、绑定请求。座位分配与绑定必须原子完成，否则两个 `join` 并发会拿到同一个座位。做法是 `Room` 上持锁完成「分配座位并生成 layout」与「构造绑定表」两步，再在锁外发 HTTP，失败则重新持锁回滚座位。回滚必须幂等，因为 HTTP 失败可能在服务端已部分生效。

`bindSeats` 的接口语义是整表声明，天然幂等：重放同一份表等于声明同一目标状态。这是选整表声明而非增量指令的原因。前置条件是把座位表当目标状态而不是一串操作序列，因此 Go 侧重试不需要知道上一次走到哪一步。

### 8.3 上限校验

`maxPeers` 来自 Go 的配置文件，取值 2 到 9。加载时校验：

```go
func (c Config) Validate() error {
    if c.MaxPeers < 2 || c.MaxPeers > 9 {
        return fmt.Errorf("maxPeers must be in [2, 9], got %d", c.MaxPeers)
    }
    return nil
}
```

`join` 时再校验一次实际人数。满员返回 `ROOM_FULL` 并拒绝入会，不排队不降级。

上限只在 Go 侧。ZLMediaKit 不知道这个数，也不校验。理由见 10.1。

### 8.3.1 房间口令

`room_password` 是 `sigConf.ini` 的 `[signaling]` 项，与 `max_peers` 一样只来自这份文件。启动参数只剩 `-c`，没有同名 flag，也没有环境变量覆盖。空串表示该部署不做校验，行为与引入口令前完全一致。

校验在 `handleJoin` 的第一步，早于座位分配与 takeover。这个顺序是安全要求而非实现细节：
takeover 只凭 `user_id` 就能顶掉在线成员的座位并关闭其连接，校验放到它之后就等于没有校验。
见 §6.3 的 `AUTH_FAILED`。

启动时校验长度：非空但少于 4 个字符拒绝启动。这不是密码强度策略，而是拦住「看起来有保护
其实没有」的配置。口令比较用 `crypto/subtle.ConstantTimeCompare`，避免逐字节比较泄漏匹配
前缀长度。

### 8.4 媒体源命名

`app` 用 `roomId`，`stream` 用 `userId`。

`MediaTuple` 的 `app` 是自由字段，无合法性校验，用作房间 ID 可行。收益是按房间枚举成员变得直接：

```cpp
MediaSource::for_each_media(cb, "", vhost, room_id, "");
```

三条约束要写进 Go 的入参校验。`roomId` 不得含 `/`，因为它是 URL 路径段。`roomId` 与 `userId` 只允许字母、数字、短横线、下划线，避免 URL 编码歧义。若开启了录制或 HLS，`roomId` 会成为目录名。

## 9. 前端

`www/webrtc_sfu/`，与既有 `www/webrtc/` 同级，由 `[http] rootPath=./www` 直接托管。

不用 `ZLMRTCClient.js`。它按单路流设计，`Endpoint` 封装了「一条视频一条音频」的假设，要在 offer 里写死 N 条 m-line 需要直接控制 `RTCPeerConnection`。

三个文件：

- `index.html` 按 layout 渲染 video 容器与占位。
- `client.js` 信令、offer 构造、`srcObject` 绑定。
- `stats.js` 用 `getStats()` 显示每路码率与丢包，排查「某路黑屏」时必需。

`srcObject` 绑定按 `mid` 索引，不按参会者顺序。这是座位可换人的前提：换人时只换 `srcObject`，DOM 不重建。

### 9.1 一次协商的计数器

`client.js` 在 `window.__sfuNegotiationCount` 上累加 `createOffer` 的次数，整个会议期间必须
是 1。这个值只用于测试与排障，不参与任何业务判断。

它存在是因为「一次协商固定到会议结束」是本设计的地基，而退化的表现形式恰恰是这个数字变成
2、3、4：只要有人把换人写成重新协商、把切档位写成 `setLocalDescription`，连接表面上还好，
但座位换人与 `RtpSwitchCorrector` 这两条机制同时失效。服务端看到的只是同一条 WebSocket 上
来了几个 `offer`，看不出「页面自己偷偷又协商了一次」，所以计数器必须在浏览器里。

### 9.2 下行窗格必须由 `seat_update` 驱动，不能用 track 状态推断

空座位同样会触发 `ontrack`：Layout 里每条下行 m-line 都存在，`event.transceiver.mid` 也
正常。因此「收到 track」不能作为「这个座位有人」的判据。

用 `track.muted` 判断也是错的。实测确认：空座位的 track 在 `ontrack` 那一刻 `muted` 就是
`false`——那是它的初值，只有在收到过包、随后又断流之后才会变 `true`。按它建窗格会让单人房间
出现两个黑块。

唯一的权威来源是 `seat_update` 的 `user_id`：为 null 的座位不渲染窗格，有人的座位才建窗格，
再把 `ontrack` 留档的 stream 挂上去。票 04 因此只留档不渲染，窗格渲染在票 05。

#### 窗格以 `seat_id` 为键，不以 `mid` 为键

`mid` 在整个会议期间固定，但它标识的是 Layout 里的一条 m-line，不标识座位本身。座位换人时
`mid` 不变、`seat_id` 也不变，变的是 `user_id`。所以窗格的身份必须是 `seat_id`，`mid` 只用来
查「这个座位的下行流挂在哪」。

反过来的映射（`mid` → `seat_id`）从 `join_accept` 的 `layout.mids` 建一次即可：Layout 在入会时
就固定，座位换人不改它。

#### 渲染必须朝「目标集合」对齐，不能按事件追加

`seat_update` 是整房快照，不是增量，而且重复下发是可能的：接管会推一份，随后媒体面
`on_stream_changed` 的 `resolved` 翻转又推一份。所以渲染的做法是「先算出应该存在的座位集合，
再对齐已有窗格」，而不是「收到一个就 append 一个」。

这样重复快照天然幂等，座位换人也只是同一个窗格里换名字与流，DOM 不重建。若按事件追加，重复
的快照会直接产生重复窗格。

#### `resolved` 由真变假必须隐藏 video 元素

`resolved` 为假表示该占用者的源还没在媒体面注册。此时要退回占位，且**必须把 video 元素设为
hidden**：只显示占位而不隐藏 video，最后一帧会冻在屏幕上，看起来像画面卡住而不是人走了。

反向也有一条：`resolved` 由假变真时要重新尝试挂流。发布者退会后重推、座位换人后新占用者开始
推流，走的都是这条路径，而 `ontrack` 不会因为同一颗源重连而再次触发。不重挂的话窗格会永远停在
占位上。

#### autoplay 被拒不等于没有画面

`play()` 返回的 Promise 被拒（自动播放策略、无用户手势）时不能退回占位。占位表达的是「这个人
还没有画面」，而 `play()` 失败仅仅意味着「浏览器没自动播」。把两者混为一谈会让画面永远不出现，
而用户本可以点一下播放。实测确认：无头 Chromium 里 `play()` 稳定被拒，若把失败当占位，远端画面
一次都不会显示。

### 9.3 媒体控制：既不能摘轨，也不能只置 enabled

静音与关摄像头看起来都是「把一路媒体关掉」，但两者的正确实现不同，且都不能碰 SDP。

**静音用 `track.enabled = false`。** 不摘轨：`removeTrack` 会让 m-line 变 inactive，媒体面的方向
与 SSRC 随之变化，等价于重新协商。也不重新取流：麦克风重新打开有可感知的延迟与权限抖动。
`enabled = false` 只停编码，m-line 与 SSRC 全都不动。

**关摄像头必须 `stop()`，不能只置 `enabled = false`。** 置 false 的效果是「继续发空帧」，别人的
窗格里会冻在最后一帧上，看起来像画面卡住而不是「他关了摄像头」。`stop()` 释放设备，语义才是
关摄像头。重新打开时重新取流并 `replaceTrack`。

**判据只能从会话状态读。** 关摄像头之后 video 元素的 `srcObject` 是空的，DOM 上看不出「这条轨
是被 stop 了还是被 disable 了」。只置 `enabled = false` 的实现能通过全部界面断言（实测），所以
「关摄像头释放设备」这一条必须查会话里的 `videoTrack.readyState`。

### 9.4 切档必须「先停旧轨」，与常识相反

同一台摄像头**同时只能交付一路流**。旧轨还活着时再 `getUserMedia` 请求更高的档位，会被硬件
降级：实测在假设备上，720p 轨活着时请求 1920×1080 只拿到 1280×720，把旧轨 `stop()` 之后再
请求才拿到 1920×1080。

所以切档的顺序是「停旧轨 → 取新流 → `replaceTrack`」，而不是直觉上的「取新流 → 换轨 → 停旧轨」。
后者的好处是取流失败时旧轨还在，但在单摄像头设备上根本拿不到更高档位——档位切换会静默地变成
「标签变了、画面没变」。

代价是失败时没有旧轨可回滚，必须按原档位**重新取一次流**。这条回滚路径自己也要重画窗格：成功
路径的重画在 `applyTier` 里，回滚不经过它，漏掉会让窗格仍挂着已 `ended` 的旧 `srcObject`
（实测：轨是 live，video 元素上却是死的）。

**交付尺寸要核。** 摄像头可以接受约束却给更小的画面。切完之后用 `getSettings()` 的短边与档位
比对（容差 10%，编码与裁剪会差几像素到几十像素），不符就算切换失败。不核的话档位标签就是假的。

**档位裁剪靠 `getCapabilities()`，不能靠 `getSettings()`。** 默认流是 640×480，用当前尺寸判断会
把一台支持 4K 的摄像头判成只支持 480p（实测：假设备默认 640×480，capabilities 声明到 3840）。
只有 `height.max` 能回答「这个摄像头能不能到 1080p」。

**入会时就该按默认档位的约束取流。** 无约束 `getUserMedia` 给 640×480，而界面写着高清 720p，
两者不一致。先按 720p 的 `ideal` 取，失败再退回无约束——`ideal` 不强制，所以不会因为设备不支持
就入不了会。

### 9.5 布局数学必须离开 `client.js`

窗格的列数规则与 pin 的映射都是纯算术，但它们原本住在 `client.js` 里，而那个文件一加载就
`getElementById` 并读 `location.protocol`——Node 里根本 require 不了。票 07 要求这部分可在无
浏览器环境单测，所以拆成 `www/webrtc_sfu/js/layout.js`，UMD 包裹，浏览器侧当普通 `<script>` 用
（挂 `window.SfuLayout`），Node 侧 `require`。单测在 `tests/js/layout.test.js`，用内置的
`node:test`，不引入任何 npm 依赖。

**列数由容器尺寸算，不再写死。** 票 07 的那张表（1 人 1 列、2 人 2 列、3–4 人 2 列、5–6 人
3 列、7 人以上 3 列）里的「9 人 → 3 列」是当时的容器尺寸算出来的结论，不是人数决定的。票 11
给会议页加了 320px 的常驻侧栏，窗格区的宽度因此成了变量（侧栏常驻时是视口减 320px，抽屉时是
全宽），同一串人数在不同宽度下最合适的列数并不相同。所以 `gridFor` 的签名从 `gridFor(count)`
变成 `gridFor(count, width, height)`：**测量留在 `client.js`，算术留在 `layout.js`**。

算法是：列数越多，每列越窄、行数越少；CSS Grid 的 `1fr` 列宽是容器宽平均分的，所以列宽由
宽度定死、不能为了塞得下而把窗格压扁——窗格保持 16:9 是要保住的东西。于是唯一能动的旋钮是
列数：从 1 开始往上试，取第一个「所有行加起来不超过容器高度」的列数。列数越少每列越宽，所以
第一个放得下的就是窗格最大的。**容器越宽越扁，列数越多；越窄越高，列数越少。** 行高因此是
`auto` 而不是 `1fr`：窗格的高度由宽度推出来，写死 `1fr` 会把窗格拉成别的比例。

**pin 是移动元素，不是重建。** 把窗格从网格搬进主舞台用 `appendChild`：从文档摘下再插回，
`<video>` 的 `srcObject` 与播放位置都保留（HTML 规范如此，只有 `load()` 会重置）。重建（或
`cloneNode`）会丢掉已挂的流，而 `ontrack` 对已协商的 transceiver 不会再触发，结果是被 pin 的
人一直黑屏。所有其他 pin 断言在重建的实现在都能通过，必须单独立一条「元素与流同一性」的断言
才看得见。

**pin 的三种点击没有区域之分。** 主舞台与被 pin 的窗格是同一个元素，所以「点主舞台」在 DOM 上
就是「点那个窗格」。`nextPinned` 用「点的就是被 pin 的那个」表达还原，省掉一层包装元素。

**「被 pin 者离开自动还原」不需要分支。** 它落在 `viewFor`：pinned 身份不在可见集合里就等于没有
pin。删窗格与重置 pin 因此是同一件事，不会出现「主舞台空着」。但**状态本身要一起清掉**：
`session.pinned` 记着的那个身份已经不在房间里了，留着会让 `__sfuTestView()` 报出一个不存在的
pinned，下一个人进来时 `viewFor` 还要先把这个陈旧身份判掉。

**pin 状态下网格不写几何。** 网格已隐藏，再写 `grid-template-columns` 只会让断言读到一个与当前
视图无关的列数。

**「网格 / 演讲」切换是 pin 的投影，不是第二套真相。** 顶栏那个分段控件显示的是「谁被钉住了」，
按钮只是把 pin 改掉：网格 = 取消钉住，演讲 = 钉住正在说话的人。两个人时布局固定成「一个大窗 +
一个角落小窗」，没有第二种排法可切，整个控件隐藏——留一个按了没反应的按钮比没有更糟。

### 9.6 未读不是一个布尔值，是一张状态迁移表

票 08 要「面板关着来消息就加红点」「打开且有焦点就清掉」「打开但失焦不算已读」。这三条一起写进
渲染函数，会变成一个 `if (open && focused && !something) dot.hidden = ...` 的表达式，没人能逐条
验证，改动时也看不出改坏了哪条。所以整块抽成 `www/webrtc_sfu/js/chat.js` 的纯状态机，三个字段
`{tab, focused, unread}` 与三个迁移：`receive` / `selectTab` / `setFocus`，
外加两个只读投影 `showsDot` / `titleFor`。渲染层把返回值原样画出来，不自己再推一遍未读。

**`tab` 是字符串而不是布尔。** 票 08 时这个字段叫 `open`，取值 `'closed'` / `'open'`；票 11 之后
聊天搬进侧栏成为其中一个面板，「聊天是不是开着」与「侧栏选中哪个面板」成了同一件事，所以字段
改名 `tab`，取值 `'people'` / `'chat'`。取值域换了，字段数与迁移数没变。用布尔值的话，「默认停在
参会者」与「聊天开着」在代码里会长得一样，读起来要靠上下文推断。

**焦点要接三个事件。** 只接 `focus`/`blur` 不够：切到别的窗口时 `window` 仍是 focused，
`document.hasFocus()` 才变假；切到同一窗口的另一个标签页时连 `hasFocus()` 都可能仍为真，
`visibilitychange` 才是可靠信号。三者任一为假即视为失焦。

**丢弃坏帧必须发生在状态机之前。** 若先 `receive` 再判断能否渲染，一条畸形帧会点亮红点，用户
点开面板只看到空气。所以 `parseIncoming` 先返回 `null`，`receive` 只在返回非空之后调。

**标题前缀不带计数。** 票面明确要红点而非数字角标，标题同理：三条未读也是一个 `●`。单测里直接
断言标题不含数字，这样「顺手加个计数」会被拦下。

**发送不带 `from`。** 服务端会用 `_media_info.stream` 覆盖它（见 §7.6.1），客户端拼的字段完全
不被读。带上它不会出错，但会让后来的人以为它有效。本地发出的消息直接上屏并用 `session.userID`
署名：服务端只广播给别人、不回显自己，等回显就是永远看不到自己说了什么。

**空白与超长分两种反馈。** 空白静默不发送——在空输入框按 Enter 是很自然的动作，报错只会烦人。
超长要说一声，否则用户以为发出去了。通道未就绪也必须说一声；静默丢弃是最糟的失败方式。

**`isComposing` 必须检查。** 中文输入法用 Enter 确认候选词时，不检查这个标志会把半截拼音发出去。
这条只在真实输入法下出现，无头浏览器测不到，所以靠代码而非断言守住。

**面板不再是浮层。** 票 11 之前聊天面板是覆盖式的滑出浮层，靠 transform 移出视口而不是
`hidden`，理由是「关着时它不占宽度（9 人房里永久牺牲 340px 会让每格更小，这是 A 变体相对 B
变体的关键取舍）」。票 11 选了 B 变体，也就是**永久牺牲 320px 的那条路**：侧栏常驻，聊天是
侧栏里的一个 tab，面板用 `hidden` 在两个面板之间切换，那条 transform 的理由已不存在。不超过 900px
时侧栏收成抽屉，抽屉关着的时候选中态退回参会者页——不然「聊天开着」会让消息被当成已读，而
用户其实看不见。

**窗格区宽度是变量，列数因此不能写死。** 见 §9.5。

### 9.7 说话检测：三个时钟，不是一个

「谁在说话」看起来是一个布尔值，实际是三个时间尺度上互相拉扯的判定：

| 判定 | 时间尺度 | 反向约束 |
| --- | --- | --- |
| 每个窗格的描边 | 立刻（200ms 内） | 别迟钝 |
| 主舞台抢占 | 持续 1 秒 | 别被咳嗽、键盘、一声「嗯」抢走 |
| 抢占后锁定 | 2 秒 | 两个人交替说话时别每句都换 |

三个写在一个表达式里会互相抵消——把响应调快就抖，把抢占调稳就迟钝。所以 `speech.js` 的
`update` 同时输出 `speaking`（每人）与 `highlight`（唯一一个），两者用不同的时钟。票 09 的
单测就是逐个时钟钉住的。

**不能用 `audioLevel` RTP 扩展。** 下行转发时 `audio-level` 被剥掉
（`webrtc/WebRtcSfuTransport.cpp:57-90`），`getSynchronizationSources().audioLevel` 拿不到
真实值。每个远端音频流要挂自己的 `AnalyserNode` 算时域 RMS。

**阈值是 RMS 且带滞回带。** 0.02 之上算开始，0.01 之下才开始计时结束，中间保持原状。单一阈值
会在临界点反复翻转，描边一秒闪十次。

**静默超时判定必须放在「跌破下线」分支之外。** 放进分支里会漏掉滞回带：声音渐弱到 0.01–0.02
之间停住的人会永远保持说话。这是实现里最容易写出来的那种洞，单测里有一条专门拦它。

**音频元素必须独立，且 video 元素只能挂视频轨。** `ontrack` 的 `event.streams[0]` 是**整条流**
（音视频两个轨）。把它直接给 video 元素，声音会被播放两遍——video 元素一次、audio 元素一次，
听感上是回声。实测抓到过（`videoAudioTracks: 1`）。所以 `attachStreamToSeat` 显式只挂视频轨。

**静音者不参与高亮，且这道筛选在 `client.js` 而不是状态机。** 状态机自己也检查 `muted`（第二道
防线），但「谁被静音了」只有调用方知道：它来自别人的 `state` 自报，落在 `session.mutedUsers`。
单测证明状态机拒绝一个 muted 的 level，证明不了页面有没有把静音表传进去，所以票 09 另有一条
接缝断言专门验端到端。

**本人不参与高亮。** 自己的窗格亮起来只会分散注意力，而且本地预览本来就给了反馈。

### 9.8 质量点：判据是丢包率，未知不是差

三档判据是**入站**丢包率（1% / 5%），不是码率。码率低的两个原因完全相反：网络差（该报警）与
画面静止（摄像头对着白墙，编码器自然降得很低）。用码率判定会让静止画面永远显示「差」。

三种情形必须返回 `unknown` 而不是 `poor`：流还没到、报告还没有、包太少（不足 20 个，一个丢包就
是 5% 的比率没有意义）。把它们显示成「差」会让用户以为对端有问题。

按 `mid` 精确匹配报告，不按 m-line 顺序：顺序随 Layout 变，`mid` 稳定。

未知点用**空心环**而不是灰色实心点。灰点读起来像「差但没红」，空心环才表达「还没有数据」——差别
在于它不作任何评价。

### 9.9 设备切换：exact 的设备、ideal 的分辨率

`deviceId` 用 `exact`：用户明确指定了一颗设备，给到别的就是没执行指令。分辨率档位相反，用
`ideal`：它的语义是「我要这个清晰度，尽力而为」。两者用错会分别导致「切了没生效」和
「设备不支持就入不了会」。

**记住的设备没了时不猜替代品。** 有多颗同类设备时按 label 或按顺序挑都会选错，而选错麦克风的
后果是用户对着错误的设备说话且不知道。回落到系统默认是唯一不会造成这种误解的选择，且必须
提示——用户的选择被静默丢掉了。

**回落判定发生在刷新下拉时，不等 `getUserMedia` 失败。** 等到失败时已经分不清是「设备没了」还是
「被别的程序占着」。按 `enumerateDevices` 的列表判断能给准确提示；`getUserMedia` 的异常只能给
一个模糊的错。

**未授权时的占位条目必须过滤。** 浏览器在拿到权限前会返回 `deviceId` 为空串的条目（只有 kind 与
label）。不过滤会让「列表非空」被误判成「设备还在」。

**拔掉摄像头不自动重开。** 用户可能本来就关着它，重新取流会点亮指示灯。只在它原本开着时回落。

### 9.10 部署必须显式设置 `[rtc] externIP`
不设置时媒体面从本机网卡推导 ICE 候选地址，在回环或容器环境下会得出 `1.0.0.127` 这样的非法
地址（实测，来自 `SockUtil::get_local_ip` 对 `SIOCGIFCONF` 结果的误读）。answer 里也照实
下发这个地址，浏览器连不上，ICE 永远停在 `new`。

页面上的表现是最难排查的一类：**入会成功、本地预览正常、没有任何报错，但远端一个人也看不到、
一个人也听不到**。因为协商本身完全成功，只是媒体通道从未建立。

因此部署时必须写 `externIP`。回环联调用 `127.0.0.1`，公网部署写对外的那个 IP，且 NAT 场景
下外网映射端口必须与 `[rtc] port` 一致（`conf/config.ini` 里该条目已有同样说明）。

`tests/integration/test_web_frontend.py` 的媒体面配置显式写了 `externIP=127.0.0.1`。

## 10. 关键取舍

### 10.1 上限校验放 Go，ZLMediaKit 不校验

浏览器可以绕过 Go 直连 `/index/api/webrtc`，该接口无鉴权。所以上限校验在原理上可被绕过。

仍然选择放 Go，原因是上限是业务策略，不是安全边界。在 ZLMediaKit 侧加校验，需要在 C++ 里再实现一遍 m-line 计数与上限判断，与「配置都在 Go」的决定冲突，且绕过者可以直接伪造一份合法 offer。真正的边界是网络层，部署时 ZLMediaKit 的 HTTP 端口不对公网开放。

若日后需要加固，正确做法是给 webrtc 相关 API 加 hook 鉴权，不是校验 m-line 数。这条要写入 ADR。

### 10.2 SDP 大小

9 人满员时 18 条 media m-line 约 48 KB（见 2.4），远超 `maxReqSize` 的 40960。超过即断连，且基类无覆盖。

三条可选路径，评审决定取第 1 条，另两条留作记录。

1. 部署侧把 `[http] maxReqSize` 调到 131072。零代码，但改的是全局 HTTP 行为。**本次采用。**
2. 压缩 offer：video m-line 只保留实际会用的 codec，一条 video m-line 可从 3974 字节降到 1500 字节量级。需要在 Go 侧解析并重写 offer，增加一个 SDP 解析依赖。
3. 下行改为一条 video m-line 承载多路（同一 m-line 多 SSRC）。改动最大，且与「mid 即座位」的模型冲突。

第 1 条把上限从 40960 提到 131072，为 9 人满员的 48 KB 留出约 2.7 倍余量。初稿按 37 KB、1.7 倍余量取过 65536，m-line 清单补全后（见 §13 第 6 条）对 65536 只剩约 1.35 倍，浏览器 codec 列表更大时可能逼近，故上调。9 人是本次的硬上限，不做人数扩张，因此不需要第 3 条。部署时必须同改 `conf/config.ini` 的 `[http] maxReqSize`，否则 PR 6 的验收无法通过。

### 10.3 纯转发而非混流

9 人每路 1.5 Mbps 时，每人下行 8 路约 12 Mbps，全场合计约 108 Mbps 服务器出口带宽。这是纯转发（SFU）的固有代价。选它是因为实现直接，且 ZLMediaKit 的 `MediaSource` ring 天然扇出。混流是后续独立议题。

### 10.4 RTCP 反馈

沿用 `WebRtcPlayer` 默认配置：NACK 加 TWCC（`_remb_bitrate` 非零时 TWCC 关闭，见 `webrtc/WebRtcTransport.cpp:700`）。

状态量级不大。NACK 每 m-line 一份，9 路下行是 9 份 `NackList`。TWCC 整个 transport 一份 `TwccContext`，不随 m-line 数增长。

## 11. 迭代规划

每个 PR 是一个可独立验证的单元，各自给出验收谓词。PR 之间按此顺序依赖。

### PR 1 文档与领域词汇

- 依赖：无。
- 改动：`GLOSSARY.md` 补 Room / Seat / Layout / Occupant / Member，`docs/adr/0001-single-transport-sfu-meeting.md`。
- 验收：术语与本文一致，无实现细节混入 glossary。

### PR 2 ZLMediaKit 媒体面骨架

- 依赖：PR 1。
- 改动：`webrtc/WebRtcSfuTransport.h/.cpp`、`webrtc/WebRtcSfuPlugin.cpp`，`WebRtcTransport.cpp:2237` 加一行注册。
- 验收：`type=sfu` 能用一条 offer 拿到 answer，answer 的 m-line 数与 direction 逐条镜像 offer。媒体流验证（绑定后收发）延至 PR 3。

### PR 3 座位绑定接口

- 依赖：PR 2。
- 改动：`server/WebApi.cpp` 加 `/index/api/webrtc_sfu_bind` 与 `/index/api/webrtc_sfu_info`。
- 验收：绑定两颗源到两个 Seat，`webrtc_sfu_info` 回显的 `rtp_id` 与传入一致；同一份表重复调用结果不变；换绑后 `[seat=N] source_switch` 日志出现一次。

### PR 4 Go 信令服务

- 依赖：PR 3。
- 改动：`golang/webrtc_sfu/` 全部。
- 验收：两个 WebSocket 客户端 `join` 同一房间，各拿到不同座位；第三个 `join` 在 `maxPeers=2` 时收到 `ROOM_FULL`；`leave` 后座位释放并可被新人复用。单元测试覆盖座位分配、回滚、上限校验。

### PR 5 前端 demo

- 依赖：PR 4。
- 改动：`www/webrtc_sfu/`、`tests/integration/test_web_frontend.py`。
- 验收：两个浏览器标签互看互听；一人离开后第三人补位，原参会者画面切换不需要重新协商（用 `chrome://webrtc-internals` 确认 `negotiationCount` 不增长）。
- 已落地的接缝断言（`test_web_frontend.py`，真 Chromium + 假摄像头 + 真信令 + 真媒体面）：错误口令停在入会屏且文案对应；正确口令进入会议屏且恰好一个本地预览；本地预览静音；协商次数为 1；offer 的 mid 与 Layout 一一对应且多一条 `application`；权限被拒时以只听模式入会并给出提示；空座位不出现窗格；第二个浏览器入会后第一个增加一个窗格且显示对方名字，反之亦然；一方离开后另一方的窗格消失；同一份 `seat_update` 重放两次不产生重复窗格；`resolved` 翻转在画面与占位之间正确切换且不残留冻结帧；静音只置 `enabled` 不摘轨且协商次数不增长；关摄像头后 video 隐藏、头像占位与「摄像头已关」出现、轨被 `stop()` 且协商次数不增长；三档各自的短边与所选档位相符且协商次数不增长；切档后旧轨消失、当前轨 `live`；取流失败时保留原档位并给出指名原因的提示；480p 能力下档位只剩一档；只听模式下档位控件隐藏、两个设备按钮禁用；1/3/4/6/9 人各自的列数与容器算出的结果相符且未 pin 时不出现胶片条、换矮窗口后列数跟着变；正好两人时布局是角落小窗而不是网格；三种点击各自产生预期的主舞台与胶片条成员；被 pin 的人离开后 pin 状态一起清掉、自动还原为网格且不留空主舞台；右侧栏列出全部参会者（名字、麦克风、网络质量、本地那个标「你」）且点名单不会切换主舞台；名单里不出现「主持」与「共享屏幕」；窗格区不出现纵向滚动；pin 前后发出的协议帧数不变（pin 是纯本地状态）；右栏 tab 上也有未读红点；顶栏「网格/演讲」显示的就是 pin 状态、按下它就改 pin；不超过 900px 时侧栏收成抽屉且窗格区拿回全宽；1280×720 与 640×480 两种窗口下网格窗格、主舞台、底部小窗的高度都不为 0；pin 之后窗格元素与 `srcObject` 都不被重建；聊天面板默认关闭且按钮可开可收；面板关闭时收到消息只亮红点、标题变「● 房间名 - 会议」且不含数字；打开面板后红点与前缀一起消失；消息文本与发送者名字逐字正确且不被当 HTML 解析；面板开着但窗口失焦时新消息仍算未读、切回前台才清掉；空白输入不发送也不产生气泡；通道未就绪时发送给出可见提示且不静默丢弃；畸形帧与超长帧被丢弃、不亮红点、不动标题；`Shift+Enter` 换行而单 `Enter` 触发发送；静音的参会者不被说话高亮；质量点在流未到达时为「未知」而非「差」且三档各有自己的类名与文案；每个窗格有隐藏的 audio 元素且 video 元素的流不含音频轨（否则声音播两遍）；切换麦克风前后协商次数不增长；被拔掉的记忆设备回落到系统默认、下拉随之改变、记忆被清掉且提示可见。
- 断言的有效性经过反向验证：故意破坏「按 `seat_id` 复用窗格」后幂等断言失败（`second: 2`）；破坏「`resolved` 为假时隐藏 video」后冻结帧断言失败；把静音改成 `replaceTrack(null)` 后「禁轨而非摘轨」断言失败；把关摄像头改成只置 `enabled = false` 后「释放设备」断言失败（`videoTrack: 'live'`）；切档时不先停旧轨后尺寸断言超时（拿不到 1920×1080）；把 pin 改成 `cloneNode` 后「元素与流同一性」断言失败（`videoMarker: None`）；改列数规则、去掉「点主舞台还原」、让被 pin 者离开后仍显示主舞台，分别使对应的纯函数单测失败。八条都先确认能失败，才算通过。票 07/08 另有五条：把打开面板改成不清未读、「打开且失焦」改成算已读、标题加上计数，分别使对应的状态机单测失败；把消息渲染改成 `innerHTML` 后「逐字且不解析 HTML」断言失败（`<script>` 被吃掉）；通道未就绪时不提示后「不静默丢弃」断言失败；把「丢弃坏帧」挪到状态机之后后「坏帧不点亮红点」断言失败（`unread: True`）；去掉 `shiftKey` 检查后换行断言失败（拿到 `'line1line2'`）。票 09 另有七条：把静默超时判定挪进「跌破下线」分支后「带内仍超时」单测失败；去掉冷静期、去掉 hold、去掉「已离开者不阻塞主舞台」的存在性检查，各自使对应的抢占单测失败；把 `unknown` 改成 `poor` 后三条质量单测失败；让回落去猜一颗替代设备后两条设备单测失败；把 video 元素改挂整条流后「video 流不含音频」断言失败（`videoAudioTracks: 1`）；在切换设备后补一次 `createOffer` 后「不重协商」断言失败（`got 2`）；去掉静音筛选后「静音者不高亮」断言失败（`speaking: ['2']`）。票 11 另有六条：把列数改回写死的 1/2/3 后一条布局单测失败；把 `gridFor` 的高度约束去掉后四条布局单测失败；把 `chatState.tab` 写回二值后两条未读转移单测失败；把 `session.pinned` 的清理去掉后「被 pin 者离开后不留陈旧 pin」断言失败（等 `pinned === null` 超时）；把 pin 的委托改成认 `.people-row`、给行挂上 `data-seat-id`，同时把 `.sidebar` 从排除名单去掉后「点名单不切换主舞台」断言失败（只做前一半时排除名单会挡住，断言照样过）；pin 时改成 `cloneNode` 重建后「元素与流同一性」断言失败（票 07 原有）。
- 布局数学的纯函数单测在 `tests/js/layout.test.js`（`node tests/js/layout.test.js`，`node:test`，零依赖）：列数由容器宽高与人数算出（同一串人数在三种形状的窗格区里给出三种列数）、宽而扁的容器排成一行、窗格保持 16:9 且总宽总高都不超过容器、每块都有位置、容器越大每块越大、1–9 人的列数/行数/末行空位、三种点击的映射、被 pin 者离开后的映射、底部那一行永不包含大窗、`viewFor` 不重排也不改动输入。
- 聊天未读状态机的纯函数单测在 `tests/js/chat.test.js`（同上，零依赖）：四条要求的转移逐条（停在参会者页来消息算未读、切到聊天页且有焦点算已读、切到聊天页但失焦仍算未读、切回参会者页不清未读）、认不出的面板名按没听见处理、获得/失去焦点两个方向、标题不带数字、信封解析的 17 种坏输入逐一返回 `null`、超长边界不差一、发出信封不含 `from`、空白拒绝而内部换行保留、迁移不改动输入。
- 说话检测状态机的纯函数单测在 `tests/js/speech.test.js`：滞回三态（上线立刻、带内不动、下线计时）、静默超时（含带内仍超时这条最容易漏的）、静音者完全不参与、静音立刻熄灭、hold 未满不抢占、hold 按开口时刻算、高亮者说话时不被打断、冷静期锁定、已离开者不阻塞、短促噪声不抢台、同时够格取最早、缺席者即刻消失、坏 RMS 当静默、不改动输入。
- 设备回落与统一质量判定的纯函数单测在 `tests/js/devices.test.js`：keep/default/fallenBack/none 四态、回落不猜替代品、空 deviceId 占位不算设备、空串请求视作无偏好、按 kind 过滤、exact 设备与 ideal 分辨率、干净流为 good、无报告/包太少/非数字统计为 unknown、三档阈值、负丢包钳为 0、按 mid 取报告、datachannel 报告不作来源。
- 状态自报的信封单测补齐在 `tests/js/chat.test.js`：发出不带 from 且强制布尔、缺字段或类型不符丢弃、按 kind 分流而不靠内容猜。
- **未能在 CI 与本机验证的部分：媒体是否真正流转。** Cursor 沙箱禁止浏览器绑定 UDP，
  headless Chromium 在里收集不到任何 ICE 候选（`iceGatheringState` 停在 `gathering`、
  候选列表为空，已实测），ICE/DTLS 因此停在 `new`。上述接缝断言全部不依赖媒体包，
  所以仍然有效；「互看互听」必须在允许 UDP 的环境里人工验收，不能声称已通过。

  同理，票 08 的「两个浏览器之间真正互发聊天」也依赖 datachannel 打开，而它要求 ICE/DTLS
  完成，沙箱里 `channelState` 一直是 `connecting`。所以接收路径的断言用
  `window.__sfuTestReceiveChat` 走 `onmessage` 会调的那个函数（只绕开传输层），发送路径的
  断言落在「通道未就绪时明确提示」这一条。真机上的双向收发同样要人工验收。

  同理，票 09 的说话高亮与连接质量在沙箱里拿不到真实数据：没有下行音频就没有 RMS，
  没有媒体包就没有入站报告。所以接缝断言喂的是 `__sfuTestFeedSpeechFiltered`（走
  `tickSpeech` 里同一段静音筛选）与 `__sfuTestPaintQuality`，验的是「状态到描边/质量点
  的映射」与「静音表是否真的传进去了」，不是 RMS 的数值。真实音量驱动的描边与真实丢包
  驱动的质量点要在允许 UDP 的环境里人工验收。

### PR 6 满员压力

- 依赖：PR 5。
- 改动：`conf/config.ini` 调 `[http] maxReqSize` 到 131072，加测试脚本。不改代码。
- 验收：9 人同时入会，无断连；9 个 `<video>` 同时出画；服务端 CPU 与出口带宽有记录。若不调 `maxReqSize`，应能复现断连并确认断点就在 `onRecvUnlimitedContent`，用来证明这条约束是真的。

已落地（票 10）：

- `conf/config.ini` 的 `[http] maxReqSize=131072`，注释里写明了它是「缓存阈值即硬上限」的原因。
- `tests/integration/test_config_body_limit.py`：读发布的那份配置，守 131072、守余量、并确认改的是缓存阈值而非 `maxUploadSize`。既有集成用例各自写 `config.ini` 并钉死该值，所以它们守不住发布配置。
- `tests/integration/test_web_frontend.py` 的 `full_room_case`：9 个浏览器上下文，各自 8 远端 + 1 本地窗格、3 列 3 行、协商次数恒为 1、离开与补位都不重协商。2026-12-02 实测 offer 33128 字节 / 19 条 m-line / 0 条 ICE 候选（沙箱限制）。
- CI 侧补了此前缺失的执行步骤：`linux_webrtc_sfu.yml` 原本只有 `paths` 过滤、没有任何步骤跑浏览器用例，改前端会触发 workflow 但什么都不验。现加 `playwright==1.65.2` 依赖、`playwright install --with-deps chromium`、以及跑 `test_web_frontend.py` 的步骤（信令二进制由「Go 编译与静态检查」步骤 `go build -o /tmp/sfu-signaling .` 产出）。

## 12. 验收标准

自动化验收先用 API 级，不依赖人眼，通过后再由评审人手动验收。

**API 级**

1. 构造满员 offer（`2 * max_peers` 条 m-line：上行 audio+video 各一条 `sendonly`，每个他人座位 video+audio 各一条 `recvonly`），POST `/index/api/webrtc?type=sfu`。断言 answer 的 m-line 数等于 offer，direction 逐条镜像，`a=group:BUNDLE` 包含全部 `mid`。
2. 断言下行 m-line 的 SSRC 互不冲突（`webrtc/WebRtcTransport.cpp:1078-1082` 的 `mline_index * 4` 错开）。
3. 断言 `type=sfu` 响应含可用 `token`：`DELETE /index/api/delete_webrtc` 携带 id+token 返回 200，同样参数的 POST 被拒（只接受 DELETE）。
4. `webrtc_sfu_bind` 绑定全部座位后，`webrtc_sfu_info` 回显与传入一致。
5. 换绑座位 1 从 `alice` 到 `zoe`，断言回显更新，且日志中出现一次 `[seat=1] source_switch`。
6. 重放同一份表，断言日志中不再出现 `source_switch`。这条验证差量应用没有扰动静止座位。
7. `maxPeers=2` 时第 3 个 `join` 收到 `ROOM_FULL`，且房间成员数不变。
8. `BAD_LAYOUT` 场景：offer 只有 3 条 m-line 但 layout 声明满员，断言拒绝且未创建 transport。
9. Go 单元测试：座位复用、最后一人离开房间销毁、`maxPeers` 越界拒绝。

**手动验收**（评审人在自动验收通过后执行）

1. 两个浏览器标签互看互听。
2. 一人退出，新人补位，原参会者能看到新人画面且未重新协商。
3. 9 人满员时 `chrome://webrtc-internals` 显示 `negotiationCount` 为 1。

## 13. 评审已决事项

1. SDP 大小：调 `[http] maxReqSize` 到 131072。见 10.2。部署必须同改 `conf/config.ini`。
2. 上行也走 `RtspMediaSource`，且沿用 `push_plugin` 全套（`kBroadcastMediaPublish` 鉴权、断连续推认领、延迟注销）。见 7.5。
3. 9 人是本次硬上限，不做人数扩张，因此不需要「一条 m-line 承载多路」的合并模型。
4. `roomId` 与 `userId` 字符集限制为字母、数字、短横线、下划线。中文与任意 UTF-8 不支持。
5. 一次协商固定到会议结束，不做服务端主动重协商。
6. m-line 清单补全：每人 `2 * max_peers` 条（上行 audio+video，下行每个他人 Seat 一对），9 人满员约 48 KB。初稿漏了上行 video 与下行 audio。
7. Seat 是一对 m-line（video+audio）的下行槽位，绑定/换人/解绑以 Seat 为原子单位；房间共 `max_peers` 个 Seat（编号 1 到 `max_peers`），每个成员的 Layout 只含不属于自己的 `max_peers - 1` 个 Seat，自己画面本地预览。
8. `type=sfu` 的 `/index/api/webrtc` 响应附加 `token`（其余 `type` 不变），供 Go 调用 `DELETE /index/api/delete_webrtc`；该接口只接受 DELETE 方法。
9. PR 2 验收只验 answer 结构，媒体流验证延至 PR 3。
