# webrtc_sfu_go — 媒体面探索笔记（代码地图）

Repo root（只读基线）：`/home/quhan/01_project/02_zlmediakit/zlmediakit_master`
所有 file:line 引用相对 repo root。核对时间：ticket/01 分支基线（`master` 的 webrtc_sfu PR 1–3 已合入）。

术语：见 `GLOSSARY.md`（Seat Declaration/Seat Resolution、Layout Slot、Takeover 等）。
决策依据：`docs/adr/0003-sfu-seat-source-resolution.md`（tuple 解析）、
`docs/adr/0004-room-state-owned-by-signaling-service.md`（状态归 Go）。

---

## 1. 媒体面 HTTP API（server/WebApi.cpp）

### 1.1 `POST /index/api/webrtc`（type=sfu 分支）

注册与实现：`server/WebApi.cpp:2211-2237`。

- **请求**：HTTP body 是 offer SDP 原文（`API_ARGS_STRING_ASYNC`，`allArgs.args` 即 body，
  `WebApi.cpp:2213-2214`）。query 参数：`type`（必填，`CHECK_ARGS("type")`，2212）、
  `app`、`stream`（`WebRtcArgsImp::getUrl` 必填，见下）。`secret` **不校验**（该 handler 没有
  `CHECK_SECRET()`）。
- **vhost 来源是 Host 头**：`server/WebApi.h:357-383`：

```171:178:server/WebApi.h
    std::string getUrl() const {
        auto &allArgs = _args;
        CHECK_ARGS("app", "stream");
        return StrPrinter << RTC_SCHEMA << "://" << (_args["Host"].empty() ? DEFAULT_VHOST : _args["Host"].data()) << "/" << _args["app"] << "/"
                          << _args["stream"] << "?" << _args.getParser().params() + "&session=" + _session_id;
    }
```

  即 `MediaInfo` 拿到的 url 是 `rtc://<Host 头>/<app>/<stream>?<query 串>&session=<id>`。
  `MediaInfo::parse`（`src/Common/MediaSource.cpp:583-634`）把 host 解析为 vhost：
  `localhost` 或 IP 字面量 → `DEFAULT_VHOST`（602-606）；query 里 `vhost=` 可覆盖（623-627）；
  `enableVhost=0`（默认）时一律 `DEFAULT_VHOST`（628-632）。**这就是 spec 里
  "-zlm 必须是 IP 或 localhost" 约束的机制**（否则各成员 vhost 不同 → vhostMatches 不过）。

- **成功响应**（`WebApi.cpp:2219-2230`）：HTTP 200，JSON：

```2221:2230:server/WebApi.cpp
                val["sdp"] = handler.getAnswerSdp(offer);
                val["id"] = exchanger.getIdentifier();
                val["type"] = "answer";
                if (type == "sfu") {
                    // 会议成员离开时需要 DELETE /index/api/delete_webrtc 的 id+token。
                    // 仅 sfu 暴露 token：不改动既有 push/play 的删除防护强度。
                    val["token"] = exchanger.deleteRandStr();
                }
                invoker(200, headerOut, val.toStyledString());
```

  即 `{"code":0, "sdp":"<answer>", "id":"<transport id>", "type":"answer", "token":"<delete token>"}`
  （`token` 仅 type=sfu 有）。`val` 初始即 `{"code":0}`（`WebApi.cpp:200-201`）。
- **失败响应**：handler 内部 try/catch（2231-2235）→ HTTP **200**，`{"code":-400, "msg":"<ex.what()>"}`。
  `API::Exception == -400`（`server/WebApi.h:49`）。`already publishing` 也从这里出（见 §5）。
- **id/token 含 URL 保留字符**：whip/whep 处特意用 `HttpArgs` 编码（`WebApi.cpp:2250-2255`
  注释 "Encode query params since transport id/token may contain '+' or '/'"）。Go 客户端把
  id/token 放 query 时必须 `url.QueryEscape`。

### 1.2 `POST /index/api/webrtc_sfu_bind`（整表声明）

注册与实现：`server/WebApi.cpp:2304-2337`。JSON body（`API_ARGS_JSON_ASYNC`）：

```json
{"id": "<transport id>", "seats": [
  {"seat_id": "1", "video_mid": "2", "audio_mid": "3", "rtp_id": "bob", "stream": "bob"},
  {"seat_id": "3", "video_mid": "6", "audio_mid": "7", "rtp_id": null, "stream": null}
]}
```

- `id` 必填（`CHECK_ARGS("id")`，2305）；不校验 secret（无 `CHECK_SECRET()`）。
- `seats` 每项字段名见 `bindSeatsOnTransportThread` 解析（`webrtc/WebRtcSfuTransport.cpp:511-521`）：
  `seat_id`、`video_mid`、`audio_mid`、`rtp_id`、`stream`；`rtp_id`/`stream` 可为 JSON null。
  `rtp_id` 为空即该座位空置，`stream` 一律忽略（565-570）。
- transport 不存在或不是 SFU → `ApiRetException("webrtc transport not found or not an sfu transport", API::NotFound /*-500*/)`（2306-2310）。
- **鉴权先于绑定**：`NOTICE_EMIT(BroadcastSfuBindAuthArgs, kBroadcastSfuBindAuth, id, sender, auth_invoker)`（2330-2331）。
  hook 的 err 非空 → `{"code":-400, "msg":<err>}`（2314-2319）。无人监听该事件则默认放行（2332-2336）。
- **成功响应**（2321-2328）：`{"code":0, "seats":[<每座位回显>]}`。绑定内部校验抛错时保留
  `{"code":-400, "msg":<CHECK 文本>}`（`WebRtcSfuTransport.cpp:446-455` 造 err；2322-2326 透传）。
- **每座位回显字段**（`fillSeatState`，`webrtc/WebRtcSfuTransport.cpp:475-497`）：

```488:497:webrtc/WebRtcSfuTransport.cpp
    item["bound"] = !rtp_id.empty();
    item["resolved"] = resolved;
    // 回显声明的 stream，让调用方能核对拼写：源解析失败时这是唯一的排查线索
    item["stream"] = stream.empty() ? Json::Value(Json::nullValue) : Json::Value(stream);
```

  完整形状：`{"seat_id": "...", "rtp_id": <str|null>, "bound": bool, "resolved": bool, "stream": <str|null>}`。
  `bound` = 声明生效（有占用者）；`resolved` = 声明解析到实际存在的源。二者正交（ADR-0003）。
  差量语义：未出现在 seats 里的已绑定座位视为空置并被 detach（`WebRtcSfuTransport.cpp:635-644`）。

### 1.3 `POST /index/api/webrtc_sfu_info`（回显）

注册与实现：`server/WebApi.cpp:2340-2352`。请求 `{"id": "..."}`（或 query `?id=`）。
响应 `{"code":0, "seats":[...]}`，每座位在 §1.2 回显字段之上再加 per-track 统计
（`getSeatInfoListOnTransportThread`，`webrtc/WebRtcSfuTransport.cpp:664-693`）：

```json
{"seat_id":"1","rtp_id":"bob","bound":true,"resolved":true,"stream":"bob",
 "video":{"mid":"2","ssrc":..., "rtp_id":"bob","bytes":123,"packets":45},
 "audio":{"mid":"3","ssrc":..., "rtp_id":"bob","bytes":123,"packets":45}}
```

`bytes/packets` 来自 `track->rtcp_context_send`，无 track 时为 0（676-688）。无 track 时该
mid 条目缺 ssrc/rtp_id/bytes/packets（只有 `mid`）。

### 1.4 `DELETE /index/api/delete_webrtc`

注册与实现：`server/WebApi.cpp:2239`（URL 常量）、`2269-2283`（handler）。

```2270:2282:server/WebApi.cpp
        CHECK_ARGS("id", "token");
        CHECK(allArgs.parser.method() == "DELETE", "http method is not DELETE: " + allArgs.parser.method());
        auto obj = WebRtcTransportManager::Instance().getItem(allArgs["id"]);
        if (!obj) { invoker(404, headerOut, "id not found"); return; }
        if (obj->deleteRandStr() != allArgs["token"]) { invoker(401, headerOut, "token incorrect"); return; }
        obj->safeShutdown(SockException(Err_shutdown, "deleted by http api"));
        invoker(200, headerOut, "");
```

- **DELETE-only**：非 DELETE 走 `CHECK` → `AssertFailedException`（`src/Common/macros.h:36-38`）
  → 被 dispatcher 的 `catch (std::exception)` 捕获（`WebApi.cpp:362-364`）→ HTTP **200**，
  `{"code":-400,"msg":"http method is not DELETE: POST"}`。
- 成功：HTTP 200，**空 body**。id 不存在：HTTP 404 纯文本 `id not found`；token 不符：HTTP 401
  纯文本 `token incorrect`（注意这里是裸状态码+纯文本，与其他接口的 JSON 包裹不同）。
- `safeShutdown` 等价于优雅关闭 transport；上行源所有权在 transport 析构时释放（§5）。

---

## 2. webrtc/WebRtcSfuTransport.{h,cpp}（座位表核心）

### 2.1 reconcileSeatLocked —— ticket 01 的落点

签名（`webrtc/WebRtcSfuTransport.h:170`）：

```cpp
void reconcileSeatLocked(SeatBinding &binding, bool regist);
```

实现：`webrtc/WebRtcSfuTransport.cpp:370-426`。**调用点只有 2 处**：

| 调用点 | 位置 | 场景 |
| --- | --- | --- |
| `onRoomSourceChanged` | `WebRtcSfuTransport.cpp:365` | kBroadcastMediaChanged（源注册/注销）逐座位对账 |
| `bindSeatsOnTransportThread` 差量"未变"分支 | `WebRtcSfuTransport.cpp:603` | 声明未变但源可能已注册/重建，走同一对账路径 |

分支结构（370-426）：
- `binding.rtp_id.empty()` → 空位，直接 return（376-378）。
- `!regist`（380-398）：源注销 —— 断 reader、`binding.source.reset()`，**保留声明**（不清 rtp_id/stream），
  无日志。
- `regist`（399-425）：
  - `resolveSeatSource(_media_info, binding.stream)` 解析（402）；解析不到 → return（403-410）。
  - 同实例且 ring 就绪且 reader 都在 → return（411-413），不重挂（避免重灌 GOP）。
  - **`src.get() != current.get()`（413-422）—— 实例变化分支，ticket 01 在这里加日志**：

```413:425:webrtc/WebRtcSfuTransport.cpp
    if (src.get() != current.get()) {
        // 解析到的是另一个实例（重连续推新建的源），它的 seq/ts 重新编号，
        // 必须当作一次换源，否则接收端 jitter buffer 会把编号回退判成丢包/乱序。
        switchSeatTracksLocked(binding, binding.rtp_id);
        binding.video_reader.reset();
        binding.audio_reader.reset();
    }
    binding.source = src;
    attachReadersLocked(binding);
```

  - 同实例但 ring/reader 不齐：跳过 switch 分支，`binding.source = src` + `attachReadersLocked`（423-425）。

**现有唯一的 source_switch 日志**在 bind 应用变更时（`WebRtcSfuTransport.cpp:624`）：

```624:624:webrtc/WebRtcSfuTransport.cpp
            WarnL << "[seat=" << d.seat_id << "] source_switch rtp_id=" << binding.rtp_id;
```

⚠️ 集成测试数的就是子串 `[seat=1] source_switch`（`tests/integration/test_webrtc_sfu.py:297,302,308`）。
ticket 01 新行**不得包含子串 `[seat=N] source_switch`**（`[seat=1] source_switch (reconcile)` 这种
写法是该 needle 的超串，会被计入 → 违反验收），也必须给 `reconcileSeatLocked` 传入/取得
`seat_id`（当前签名只有 binding，binding 里没有 seat_id；调用点 365 有 `pr.first`，调用点 603
有 `d.seat_id` / `it->first`，改签名或加参数都行）。

### 2.2 switchSeatTracksLocked

签名（`WebRtcSfuTransport.h:145-149`）：`void switchSeatTracksLocked(const SeatBinding &binding, const std::string &rtp_id);`
实现 243-253：对 `{video_mid, audio_mid}` 各取 `getSendTrackByMid(mid)`，写 `track->rtp_id = rtp_id` 并
`track->switch_corrector.onSourceSwitch()`。调用点：267（detach 清空）、420（reconcile 换实例）、
625（bind 应用变更）。

### 2.3 resolveSeatSource 与 vhostMatches

`webrtc/WebRtcSfuTransport.cpp:29-40`：

```29:40:webrtc/WebRtcSfuTransport.cpp
static RtspMediaSource::Ptr resolveSeatSource(const MediaTuple &self, const std::string &target_stream) {
    if (self.app.empty() || target_stream.empty()) {
        return nullptr;
    }
    // MediaSource::find 内部会按 enableVhost 自行回落 DEFAULT_VHOST，与 vhostMatches 用的是同一套归一化
    return dynamic_pointer_cast<RtspMediaSource>(
        MediaSource::find(RTSP_SCHEMA, self.vhost, self.app, target_stream));
}
```

`vhostMatches`（48-56）：`(enableVhost=0 || vhost.empty()) → DEFAULT_VHOST` 后比较，必须与
`MediaSource` 构造时的归一化（`src/Common/MediaSource.cpp:81-84`）一致。用于
`onRoomSourceChanged` 的事件过滤（348-350：`tuple.app != _media_info.app || !vhostMatches(...)` 即忽略）。

### 2.4 bindSeatsAsync / 差量应用

- `bindSeatsAsync(const Json::Value &seats, cb)`：`WebRtcSfuTransport.cpp:428-458`。切到 transport
  poller 线程执行（`ring->attach` 有线程亲和断言），cb 也在 transport 线程回调；CHECK 抛错包成
  `{"code":-400,"msg":...}`（446-455）。
- `bindSeatsOnTransportThread`：499-662。校验规则（实现契约，Go 侧可据此写错误匹配）：
  - `seat_id` 必填；`video_mid/audio_mid` 必填且不同（517-520）。
  - mid 必须存在于 **answer SDP**（`_answer_sdp->getMediaByMid`，522-527）；`video_mid` 必须是
    video m-line、`audio_mid` 必须是 audio m-line（528-531）。
  - 必须是**可发送**的 m-line（answer 里 sendonly；`canSendRtp`，532-536）——上行 mid 会被拒，
    错误文本含 `not a sendable m-line`（测试断言这个子串）。
  - 同一 mid 不得被两个座位占用（543-551，错误 `video_mid used by more than one seat: ...`）。
  - `rtp_id` 非空则 `stream` 必填（563-572）；`rtp_id` 为空则 `stream` 清空忽略（564-570）。
  - 差量判定**只看声明**（rtp_id/video_mid/audio_mid/stream），不看源（581-596）；未变的座位走
    `reconcileSeatLocked(it->second, true)`（603）。
  - 变更座位：`detachSeatLocked` 旧绑定 → WarnL source_switch（624）→ `switchSeatTracksLocked`
    → `resolveSeatSource` → **先入表再挂读**（627-633，顺序不能颠倒，否则注册补挂找不到座位）。
  - 未声明的已绑定座位 detach 并 erase（635-644）。
  - 回显逐座位 `fillSeatState`（646-661）。
- `detachSeatLocked`（255-268）：断 reader + 清 `source` + **清 rtp_id/stream**（空出座位）+
  `switchSeatTracksLocked(binding, "")`。
- `attachReadersLocked`（270-343）：源无 ring 即跳过（等注册事件补挂，276-283）；`ring->attach`
  每 track 一个 reader，readCB 里按 `track->rtp_id` 比对防串流（兜底防线，305-318）、按 track 类型
  过滤（328-333）。

### 2.5 源注册监听与 onRoomSourceChanged

- `onCreate`（88-133）：整条 transport **只挂一个** `kBroadcastMediaChanged` 监听（tag==this），
  回调只按值拷 `tuple` 与 `regist`（112-117；注销事件发自 `~MediaSource`，携带 sender 引用会
  `bad_weak_ptr`），然后 `getPoller()->async` 派回 transport 线程（127-131）→ `onRoomSourceChanged`。
- `onRoomSourceChanged`（345-368）：`tuple.app == _media_info.app && vhostMatches` 才处理（348-350）；
  对 `stream == tuple.stream` 的每个座位调 `reconcileSeatLocked(pr.second, regist)`（362-367）。
- `onStartWebRTC`（172-188）：DTLS 完成后补挂所有座位 reader（MediaTrack 此时才建好）。
- `onShutdown`（227-244）：delListener + 全座位 detach + 清表。

---

## 3. Hook 管线（server/WebHook.cpp + conf/config.ini [hook]）

### 3.1 parse_http_response 契约（`server/WebHook.cpp:106-149`）

hook 响应**必须**是 HTTP 200 + JSON body 且 `code` 为**整数 0**：

```106:149:server/WebHook.cpp
static void parse_http_response(const SockException &ex, const Parser &res, const function<void(const Value &, const string &, bool)> &fun) {
    bool should_retry = true;
    if (ex) { ... "[network err]" ... }                       // 重试
    if (res.status() != "200") { ... "[bad http status code]" ... } // 重试
    // JSON 解析失败 "[parse json failed]" → 重试
    auto code = result["code"];
    if (!code.isInt64()) { "[json code]:code not int" ... }   // 重试
    should_retry = false;
    if (code.asInt64() != 0) { "[auth failed]: code:.. msg:.." } // 不重试
    fun(result, "", should_retry);
}
```

- 非 `{"code":0}`：`code!=0` → err=`[auth failed]: code:<c> msg:<msg>`，**不重试**，但被上层当
  鉴权失败（on_publish 的 invoker 收到非空 err → 拒绝）。
- code 非整数 / JSON 坏 / 非 200 / 网络错 → **重试** `hook.retry` 次（`do_http_hook`，
  `WebHook.cpp:200-214`），每次间隔 `hook.retry_delay` 秒，并刷 WarnL 日志。
- 所有 hook 请求都会带 `mediaServerId` 与自增 `hook_index` 字段（`WebHook.cpp:185-187`）。
- Go 侧五个端点**必须回 `{"code":0}`**，多余字段随意；错误也回 `{"code":0}` + 业务字段
  （见 on_sfu_bind 的 err 语义），避免被判 auth failure 并重试。

### 3.2 kBroadcastMediaPublish（on_publish）—— transport 创建的闸门

事件签名（`src/Common/config.h:98`）：
`const MediaOriginType &type, const MediaInfo &args, const Broadcast::PublishAuthInvoker &invoker, toolkit::SockInfo &sender`，
`PublishAuthInvoker = function<void(const string &err, const ProtocolOption &option)>`（config.h:93）。

**Emit 位置与顺序**（`webrtc/WebRtcTransport.cpp:2081-2140`，`push_plugin<Type>`，sfu 与 push 共用，
注册在 2258-2260）：

```2083:2139:webrtc/WebRtcTransport.cpp
    Broadcast::PublishAuthInvoker invoker = [cb, info, type](const string &err, const ProtocolOption &option) mutable {
        if (!err.empty()) {
            cb(WebRtcException(SockException(Err_other, err)));   // ← err 非空：transport 根本不创建
            return;
        }
        // …… 找已有源/断连续推认领（2092-2118）……
        if (push_failed) {
            cb(WebRtcException(SockException(Err_other, "already publishing")));
            return;
        }
        if (!push_src) { push_src = std::make_shared<RtspMediaSourceImp>(info); ... }
        auto rtc = Type::create(...);        // ← transport 在鉴权通过后才创建
        push_src->setListener(rtc);
        cb(*rtc);
    };
    auto flag = NOTICE_EMIT(BroadcastMediaPublishArgs, Broadcast::kBroadcastMediaPublish, MediaOriginType::rtc_push, info, invoker, sender);
    if (!flag) { invoker("", ProtocolOption()); }   // 无人监听默认放行
```

WebHook 侧监听（`server/WebHook.cpp:380-413`）：`hook.enable` 且 `hook.on_publish` 非空才发
HTTP（385-391）；body = `make_json(MediaInfo)`（schema/protocol/vhost/app/stream/params，
`WebHook.cpp:236-247`）+ `ip`/`port`/`id`（sender 的 SockInfo）/`originType`/`originTypeStr`
（393-399）+ mediaServerId/hook_index。响应经 parse_http_response：成功（code 0）→
`invoker("", ProtocolOption(jsonToMini(obj)))`；失败 → `invoker(err, ...)`，err 一路传到
push_plugin → `getAnswerSdp` 抛出 → `/index/api/webrtc` 返回 `{"code":-400,"msg":<err>}`。
**非空 err 在 transport 创建之前拦截，无需回滚**（spec user story 26）。

### 3.3 kBroadcastMediaChanged（on_stream_changed）

事件签名（`src/Common/config.h:43`）：`const bool &bRegist, MediaSource &sender`。
WebHook 监听：`server/WebHook.cpp:528-567`。payload：

- `regist=true`：`makeMediaSourceJson(sender)`（`server/WebApi.cpp:495-530`：schema、vhost、app、
  stream、params、createStamp、aliveSecond、bytesSpeed、totalBytes、readerCount、totalReaderCount、
  originType/originTypeStr、originUrl、isRecordingMP4、isRecordingHLS、originSock、tracks）+ `"regist": true`。
- `regist=false`：仅 `schema` + tuple（vhost/app/stream/params，`dumpMediaTuple`，
  `WebApi.cpp:415-420`）+ `"regist": false`（`WebHook.cpp:555-565`）。
- `regist` 是 JSON **bool**（true/false，不是字符串）。
- **协议过滤**：`hook.stream_changed_schemas`（默认 `rtsp/rtmp/fmp4/ts/hls/hls.fmp4`，
  `WebHook.cpp:88` / `conf/config.ini:339`）按 `sender.getSchema()` 过滤（529-543）。SFU 上行源是
  `RtspMediaSourceImp`（schema=rtsp），在默认集合内。**tuple 匹配要用 vhost 归一化**（ADR-0003）。

### 3.4 kBroadcastSfuBindAuth（on_sfu_bind）

事件签名（`src/Common/config.h:121`）：`const std::string &transport_id, toolkit::SockInfo &sender, const Broadcast::AuthInvoker &invoker`。
WebHook 监听：`server/WebHook.cpp:858-885`。

- body：`{"id": <transport_id>, "ip": <peer ip>, "port": <peer port>}`（871-875）+ mediaServerId/hook_index。
- **err 语义**：HTTP 失败 → `invoker(err)`；成功 → `invoker(obj["err"].asString())`
  （876-884）——**hook 回复 JSON 里的 `err` 字段非空即拒绝**（与 on_publish 约定一致）。
  拒绝信息原样进 `/index/api/webrtc_sfu_bind` 的 `{"code":-400,"msg":<err>}`（`WebApi.cpp:2314-2319`）。
- 无 hook URL 或未启用 → 默认放行（862-869）。

### 3.5 on_server_started / on_server_keepalive

- **on_server_started**（`reportServerStarted`，`WebHook.cpp:249-264`；在 `installWebHook` 尾部
  调用，893-895）：body 是**整个 mINI 配置表逐项**（所有配置键值对，257-259）+ mediaServerId +
  hook_index。Go 侧收到即清空 Room 表（spec story 29）。配置键 `hook.on_server_started`
  （`config.ini:348`）。
- **on_server_keepalive**（`reportServerKeepalive`，`WebHook.cpp:279-299`）：每 `hook.alive_interval`
  秒（config.ini:372，值 10.0；代码默认 30.0，`WebHook.cpp:86`）发一次，body
  `{"data": <getStatisticJson 统计对象>, "mediaServerId":..., "hook_index":...}`。
  配置键 `hook.on_server_keepalive`（config.ini:354）。Go 侧 3 次连丢标记媒体面不可用。

### 3.6 conf/config.ini [hook] 键位（299-378）

`enable=0`(302)、`on_publish=`(314)、`on_stream_changed=`(336)、
`stream_changed_schemas=rtsp/rtmp/fmp4/ts/hls/hls.fmp4`(339)、`on_server_started=`(348)、
`on_server_keepalive=`(354)、`on_sfu_bind=`(366，注释即 err 语义)、`timeoutSec=10`(369)、
`alive_interval=10.0`(372)、`retry=1`(375)、`retry_delay=3.0`(378)。
每个事件**只能配一个 URL**（ADR-0004 部署限制）。

---

## 4. SDP 约束（webrtc/Sdp.cpp）

### 4.1 校验规则

`RtcMedia::checkValid`（`webrtc/Sdp.cpp:1340-1369`）：

```1340:1352:webrtc/Sdp.cpp
void RtcMedia::checkValid() const {
    CHECK(type != TrackInvalid);
    CHECK(!mid.empty());
    CHECK(!proto.empty());
    CHECK(direction != RtpDirection::invalid || type == TrackApplication);
    CHECK(!plan.empty() || type == TrackApplication);
    CHECK(type == TrackApplication || rtcp_mux, "只支持rtcp-mux模式");
    bool send_rtp = (direction == RtpDirection::sendonly || direction == RtpDirection::sendrecv);
    if (!supportSimulcast()) {
        CHECK(!rtp_rtx_ssrc.empty() || !send_rtp);   // sendonly/sendrecv 必须带 a=ssrc
```

`RtcSession::checkValid`（1371-1394）：version==0、origin/session_name/msid_semantic 非空、media 非空、
**`CHECK(!group.mids.empty() && group.mids.size() <= media.size(), "只支持group BUNDLE模式")`（1377）**、
至少一个活跃 m-line（1379-1394）。direction 要求：每个 m-line 的 direction != invalid（application
除外）；会话至少一个 sendrecv/sendonly/recvonly/application。

**mid 可以是任意非空字符串、允许非连续**（如 `0,1,2,3,6,7`）：没有连续性校验，
`getMediaByMid` 是线性字符串匹配（1405-1411），group 只要求 `mids.size() <= media.size()`。
BUNDLE group 的 mids **少于** media 数是合法的（rejected m-section 被剔除，见下）。

### 4.2 answer 如何镜像 offer

`WebRtcTransport::getAnswerSdp`（`webrtc/WebRtcTransport.cpp:730-756`）：`loadFrom(offer)` →
`onCheckSdp(offer)`（offer 侧无额外检查，1094-1105）→ **`_offer_sdp->checkValid()`（738）** →
`createAnswer` → `onCheckSdp(answer)` → **`_answer_sdp->checkValid()`（750）**。任何 CHECK 失败抛
`AssertFailedException` → `/index/api/webrtc` 回 `{"code":-400,"msg":"<check 文本>"}`。

`RtcConfigure::matchMedia`（`Sdp.cpp:1855-2038`）逐 m-line 生成 answer：**`answer_media.mid = offer_media.mid`（1916）**、
port 由 `getAnswerMediaPort`（1917；1691-1698：offer 的 bundle-only port=0 → answer port=9，其余
原样镜像 port）、direction 由 `matchDirection(offer方向, configure方向)`（1939；1654-1680：offer
sendonly→answer recvonly、recvonly→sendonly、sendrecv→按配置、inactive→inactive）。codec 全不匹配时
整条 m-line 被丢弃（不进 answer media；RETRY 两次放宽 profile/codec 后仍失败即丢，2024-2038）——
**Go 侧 lint 必须保证 offer 的 codec 是服务端必支持的（opus/H264 等），否则 answer m-line 数会少于 offer**。

### 4.3 rejected（port 0）m-section 与 BUNDLE

- offer 生成侧：port=0 的 m-line 不进 group.mids（`Sdp.cpp:1619-1625`）。
- answer 生成侧：同样只把 `m.port != 0` 的 answer m-line 的 mid 放进 group.mids（1642-1650）。
- 即：**rejected m-section 不在 BUNDLE group 里**；`checkValid` 的
  `group.mids.size() <= media.size()` 与之兼容。Go 的 Layout（自己座位是洞）与此机制无关——
  洞是"没有 m-line"，不是 port=0 的 m-line；offer 里 m-line 数 = `2*max_peers - 2`
  （Uplink 2 条 + `max_peers-1` 对下行），mid 集合为 `{0,1} ∪ {2k,2k+1 | k≠自己的 seat}`。

---

## 5. 'already publishing' 竞态与错误文本

### 5.1 push_plugin 认领/报错（webrtc/WebRtcTransport.cpp:2081-2140）

```2092:2118:webrtc/WebRtcTransport.cpp
        auto src = MediaSource::find(RTSP_SCHEMA, info.vhost, info.app, info.stream);
        auto push_failed = (bool)src;
        while (src) {
            auto rtsp_src = dynamic_pointer_cast<RtspMediaSourceImp>(src);
            if (!rtsp_src) { break; }
            auto ownership = rtsp_src->getOwnership();
            if (!ownership) { break; }
            push_src = std::move(rtsp_src);
            push_src_ownership = std::move(ownership);
            push_failed = false;
            break;
        }
        if (push_failed) {
            cb(WebRtcException(SockException(Err_other, "already publishing")));
            return;
        }
```

**精确错误字符串是 `already publishing`**（`WebRtcTransport.cpp:2117`）。
`SockException::what()` 原样返回消息（`3rdpart/ZLToolKit/src/Network/Socket.h:73-114`，what() 在
~92-94 行 `return _msg.c_str();`），所以 Go 客户端在 `POST /index/api/webrtc` 的响应里看到的是：

```
HTTP 200  {"code": -400, "msg": "already publishing"}
```

（`code` 数值来自 `API::Exception = -400`，`server/WebApi.h:49`。msg 按**子串**匹配最稳。）

触发条件（= takeover 需要重试的窗口）：tuple 上已有源且认领失败 —— 旧 transport 未析构完，
`_owned` 仍被占（新 `userId` 相同 → 同一 stream → 同一 tuple）。

### 5.2 所有权（src/Common/MediaSource.cpp:97-111）

```97:111:src/Common/MediaSource.cpp
std::shared_ptr<void> MediaSource::getOwnership() {
    if (_owned.test_and_set()) {
        return nullptr;                 // 已被占用 → nullptr → push_plugin 判 already publishing
    }
    weak_ptr<MediaSource> weak_self = shared_from_this();
    return std::shared_ptr<void>((void *) 0x01, [weak_self](void *ptr) {
        auto strong_self = weak_self.lock();
        if (strong_self) { strong_self->_owned.clear(); }   // 析构时释放
    });
}
```

所有权随 transport 析构释放（`WebRtcSfuTransport` 持 `_uplink_src_ownership`，头文件
`WebRtcSfuTransport.h:184-186`）。transport 删除是异步的 → 新协商早于旧析构时必然短暂撞
`already publishing`；重试收敛（spec 100ms×2s）。**不要用 hook 等待释放**：从没发过媒体的成员
不会有注销事件。

---

## 6. 集成测试（tests/integration/）

### 6.1 test_webrtc_sfu.py（516 行，纯 SDP 交换，不建 DTLS）

- **SDP 构造 helper**：`make_mline`（44-59）、`make_audio_mline`（61-67）、
  `make_video_mline`（69-75）、`make_sfu_offer`（77-93，mid 0=audio sendonly、1=video sendonly、
  座位 k∈[1,8] 用 `2k` video + `2k+1` audio recvonly，BUNDLE 含 0..17 全部 mid；`MAX_PEERS=9`，
  line 31）、`parse_mlines`（96-113）。
- **MediaServer 启停**：`start_server`（114-143）CLI：
  `[server, '-c', config.ini, '-t', '2', '--affinity', '0', '--log-dir', work/'logs']`（121-122）；
  就绪探测 `GET /index/api/getMediaList?secret=...` 轮询 ≤10s（123-134）；3 次重试。
  配置模板：`configparser` 读 `conf/config.ini` 后覆盖（466-489）：`api.secret` 随机、
  `http.maxReqSize=131072`、`http.rootPath=<tmp>`、各协议端口置 0、`protocol.continue_push_ms=0`。
- **count_log**（171-189）：只统计 `work/'logs'` 目录（stdout 与文件双写，扫全目录会双计）。
- **`[seat=1] source_switch` 断言（ticket 01 绝不能改也不能让其计数变化）**：
  - `tests/integration/test_webrtc_sfu.py:297`：`assert count_log(work, '[seat=1] source_switch') == 1`（首次 bind）
  - `tests/integration/test_webrtc_sfu.py:302`：`== 1`（重放同表不切换）
  - `tests/integration/test_webrtc_sfu.py:308`：`== 2`（bob→alice 重绑恰好再切一次）
- 其他已覆盖：answer 镜像 mid/type/direction + BUNDLE 全 mid + SSRC 不撞（191-226）；
  bind/info/空位/带 stream 的空位/未知 mid/重复 mid/上行 mid（含 `not a sendable m-line` 断言，
  333-335）/unbind/DELETE+token（349-357，DELETE 200 空 body、POST 被拒）；
  on_sfu_bind hook 拒绝/放行（360-456，hook 回 `{"code":0,"err":...}`）。
- **没有** takeover/重连场景（属 ticket 08/09 新增）。

### 6.2 test_webrtc_sfu_dtls.py（344 行，aiortc 真 DTLS + ffmpeg 真推流）

- SDP 由 aiortc 生成：`build_offer`（53-63，`addTransceiver`：audio+video sendonly + 2 组下行
  recvonly）；late-publisher 场景双 PC（143-223，`run_late_publisher`）。
- **MediaServer 启停**：CLI `[server, '-c', config.ini]`（286-287），就绪探测 `getServerConfig`
  （291-303）；`ffmpeg -re ... -f rtsp rtsp://127.0.0.1:<rtsp>/room1/seed` 推真流（305-313）。
  配置（251-281）：`rtc.port/tcpPort` 真实端口 + `rtc.externIP=127.0.0.1`、`rtsp.port` 真实、
  `general.wait_track_ready_ms=2000`（解复用模式收窄，注释 252-262）。
- **`--rtsp-direct-proxy`**（236-238）：写入 `[rtsp] directProxy`（`0`=解复用/转协议：真正承载媒体
  的是 muxer 内的 `RtspMediaSource`；`1`=push 的 `RtspMediaSourceImp` 自身）。默认 1。
  ticket 01 验收要求 `--rtsp-direct-proxy 0` 下也不许挂。CI 当前只跑默认（=1）。
- 判据都是 `webrtc_sfu_info` 的 `packets` 增长（98-112、205-220），不查日志。
- `count_log`/`[seat=1] source_switch` 断言不在这个文件里。

---

## 7. 运行时/配置

### 7.1 conf/config.ini [rtc]（595-721）

关键键（mINI 全名 = `rtc.<key>`，`webrtc/WebRtcTransport.cpp:49-77` 定义，`RTC_FIELD "rtc."`）：
`icePort=0`(602)、`iceTcpPort`(603)、`enableTurn=1`(606)、`iceUfrag`/`icePwd`(614-615)、
`externIP=`(632，空=取网卡 IP，支持 `$ENV`)、`interfaces=`(639)、`port=8000`(645)、
`tcpPort=8000`(652)、`preferred_tcp=0`(720)、`timeoutSec=15`(627)。

### 7.2 GET /index/api/getServerConfig（server/WebApi.cpp:879-889）

```879:889:server/WebApi.cpp
    api_regist("/index/api/getServerConfig",[](API_ARGS_MAP){
        CHECK_SECRET();
        Value obj;
        for (auto &pr : mINI::Instance()) {
            if (pr.first == API::kSecret) { continue; }   // api.secret 被剔除
            obj[pr.first] = (string &) pr.second;
        }
        val["data"].append(obj);
    });
```

响应形状（Go 客户端要解析的）：

```json
{"code": 0, "data": [ {"api.apiDebug":"1", "rtc.icePort":"0", "rtc.externIP":"", "rtc.port":"8000", "...": "..."} ]}
```

**`data` 是单元素数组**，键是扁平的 `section.key` 字符串，值全是字符串，缺 `api.secret`。
需要 `secret`（`CHECK_SECRET`，`WebApi.cpp:803-838`：cookie 或 `?secret=`）。
Go 组 `ice_servers` 的先例：`webrtc/WebRtcSignalingSession.cpp:378-431`
（`icePort==0` 视为 ICE 关；`enableTurn` → `turn:<ip>:<port>?transport=udp` 否则 `stun:...`；
externIP 空取本机 IP —— spec 要求改取**媒体面 URL 的 host**，见 spec「ice_servers」段）。

### 7.3 [http] 与 www/ 布局

- `maxReqSize=40960`（config.ini:416）—— **默认值装不下 9 人全满 offer**，测试都覆盖成 131072；
  Go 部署文档要提醒调大。
- `rootPath=./www`（config.ini:430），`dirMenu=1`（438）。
- `www/` 现状：`www/webrtc/`（index.html、ZLMRTCClient.js、readme.txt）、`www/webassist/`
  （子模块）、`www/swagger/`、logo 等。**`www/webrtc_sfu` 就建在 `www/webrtc` 旁边**，静态页面由
  Go 进程自己托管（spec：与 WS 同源），与 MediaServer 的 www/ 无关；媒体面的 www 只是同类布局参考。

---

## 8. CI（.github/workflows/linux_webrtc_sfu.yml，105 行）

- **on.push.branches: `**`**（26-27）；**on.push.paths**（28-35）：`src/**`、`webrtc/**`、
  `server/**`、`tests/**`、`cmake/**`、`conf/config.ini`、`CMakeLists.txt`、
  `.github/workflows/linux_webrtc_sfu.yml`。**on.pull_request**（36-40）：types
  `[opened, synchronize, reopened]`，**无 paths 过滤**。
- job `sfu-integration`（ubuntu-24.04，timeout 30min，concurrency cancel-in-progress）步骤顺序：

| # | 步骤 | 命令 | 行 |
| --- | --- | --- | --- |
| 1 | checkout | `actions/checkout@v4` | 57 |
| 2 | 子模块 | `mv -f .gitmodules_github .gitmodules && git submodule sync && git submodule update --init` | 59-60 |
| 3 | 依赖 | apt: build-essential cmake pkg-config ffmpeg libssl-dev libsrtp2-dev libusrsctp-dev | 62-67 |
| 4 | **编译 MediaServer** | `cmake -S . -B build -DCMAKE_BUILD_TYPE=Release && cmake --build build -j$(nproc) && ls release/linux/*/MediaServer` | 69-75 |
| 5 | Python 依赖 | venv `/tmp/sfu-venv` + `pip install -r tests/integration/requirements.txt` | 77-89 |
| 6 | 定位产物 | `SFU_SERVER=$PWD/release/linux/Release/MediaServer` → `$GITHUB_ENV` | 91-97 |
| 7 | API 级测试 | `python3 tests/integration/test_webrtc_sfu.py --server "$SFU_SERVER"` | 99-100 |
| 8 | DTLS 测试 | `python3 tests/integration/test_webrtc_sfu_dtls.py --server "$SFU_SERVER"` | 102-103 |

  Go 构建/vet/单测/e2e 步骤插在 **#4 之后**（#5 前后皆可，注意 e2e 需要 Go 工具链与
  `$SFU_SERVER`）。触发面要加 Go 源与前端资产路径（ticket 09）。

---

## 9. Worktree build setup（环境实测，ticket 01 用）

工作区：`/home/quhan/01_project/02_zlmediakit/zlmediakit_master/.worktrees/t01`
（分支 `ticket/01-reconcile-source-switch-log`，已确认未切分支）。

**实测结论：裸 `git submodule update --init --recursive` 失败。** `.gitmodules` 指向 gitee，
代理拒绝（`fatal: unable to access 'https://gitee.com/...' : CONNECT tunnel failed, response 403`），
5 个子模块全部 clone 失败、重试一次后 abort，退出码 1，`git submodule status` 全部带 `-` 前缀。

**可用配方（已实测通过）**：用主工作区已检出的子模块做 `file://` 源 + `protocol.file.allow=always`
（git ≥2.38.1 默认禁止 submodule 走 file 传输，不加会报 `fatal: transport 'file' not allowed`）。
用 `git -c` 内联传入，**不落任何持久配置**（worktree 与主仓共享 `.git/config`）：

```sh
cd /home/quhan/01_project/02_zlmediakit/zlmediakit_master/.worktrees/t01
MAIN=/home/quhan/01_project/02_zlmediakit/zlmediakit_master
git -c protocol.file.allow=always \
    -c submodule.ZLToolKit.url="file://$MAIN/3rdpart/ZLToolKit" \
    -c submodule.3rdpart/jsoncpp.url="file://$MAIN/3rdpart/jsoncpp" \
    -c submodule.3rdpart/media-server.url="file://$MAIN/3rdpart/media-server" \
    -c submodule.3rdpart/pybind11.url="file://$MAIN/3rdpart/pybind11" \
    -c submodule.www/webassist.url="file://$MAIN/www/webassist" \
    submodule update --init --recursive
```

随后 `git submodule status` 全部无前缀、与主仓同 SHA（最终状态）：

```
 d7d601200f65f3111dbf9d20ed7f14d2654bbd6e 3rdpart/ZLToolKit
 ca98c98457b1163cca1f7d8db62827c115fec6d1 3rdpart/jsoncpp
 21c4451ff2e4c4bb1c817e606c8b4e5deac1e719 3rdpart/media-server
 ed5057ded698e305210269dafa57574ecf964483 3rdpart/pybind11
 6689195ac89462d40accd88f13dfde58902da57b www/webassist
```

注意事项：

- **不要**在设置 override 之后跑 `git submodule sync`：sync 会用 `.gitmodules` 的 gitee URL
  覆盖 `submodule.<name>.url` 配置。
- 裸 `--init` 那次失败已把 gitee 的 `submodule.<name>.url` 写进共享 `.git/config`（与
  `.gitmodules` 同值，无害）；worktree 里 `git config` 写的是共享配置，改 URL 前想清楚。
- CI 式备选（需要 github 可达、且会弄脏 worktree 的 `.gitmodules`，本环境未测网络）：
  `cp .gitmodules_github .gitmodules && git submodule sync --recursive && git submodule update --init --recursive`。
- 构建验证（AGENTS.md 判据）：`cmake -S . -B build -DCMAKE_BUILD_TYPE=Release && cmake --build build -j$(nproc)`，
  产物 `release/linux/Release/MediaServer`。前置即上面的子模块步骤。
- 主仓（`/home/quhan/.../zlmediakit_master`）保持只读：以上操作全部只写了 `.worktrees/t01`
  与共享 `.git/config` 里的 submodule URL（前者为本任务明示要求，后者是 `--init` 的固有行为）。

---

## Quick reference

| 概念 | 位置 |
| --- | --- |
| `/index/api/webrtc`（type=sfu、token） | `server/WebApi.cpp:2211-2237`（token 2228） |
| `/index/api/webrtc_sfu_bind` | `server/WebApi.cpp:2304-2337` |
| `/index/api/webrtc_sfu_info` | `server/WebApi.cpp:2340-2352` |
| `/index/api/delete_webrtc`（DELETE-only） | `server/WebApi.cpp:2269-2283` |
| `getServerConfig` 响应 | `server/WebApi.cpp:879-889`（data 单元素数组、去 api.secret） |
| `check_secret` | `server/WebApi.cpp:803-838` |
| API 码表（-400 Exception 等） | `server/WebApi.h:47-54` |
| `WebRtcArgsImp`（url=rtc://Host/app/stream） | `server/WebApi.h:357-383` |
| reconcileSeatLocked | `webrtc/WebRtcSfuTransport.cpp:370-426`（声明 `WebRtcSfuTransport.h:170`） |
| reconcile 换实例分支（ticket 01） | `webrtc/WebRtcSfuTransport.cpp:413-422` |
| reconcile 调用点 | `WebRtcSfuTransport.cpp:365`（onRoomSourceChanged）、`:603`（bind 未变分支） |
| 现有 source_switch 日志 | `webrtc/WebRtcSfuTransport.cpp:624` |
| switchSeatTracksLocked | `webrtc/WebRtcSfuTransport.cpp:243-253` |
| resolveSeatSource / vhostMatches | `webrtc/WebRtcSfuTransport.cpp:29-40` / `:48-56` |
| bindSeatsAsync / bindSeatsOnTransportThread | `webrtc/WebRtcSfuTransport.cpp:428-458` / `:499-662` |
| 座位回显 fillSeatState（bound/resolved/stream） | `webrtc/WebRtcSfuTransport.cpp:475-497` |
| info 统计（ssrc/bytes/packets） | `webrtc/WebRtcSfuTransport.cpp:664-693` |
| parse_http_response（code 必须整数 0） | `server/WebHook.cpp:106-149` |
| do_http_hook（mediaServerId/hook_index/重试） | `server/WebHook.cpp:181-226` |
| kBroadcastMediaPublish 监听（on_publish） | `server/WebHook.cpp:380-413` |
| push_plugin（emit→鉴权→才建 transport） | `webrtc/WebRtcTransport.cpp:2081-2140`（emit 2132） |
| kBroadcastMediaChanged 监听（on_stream_changed） | `server/WebHook.cpp:528-567` |
| kBroadcastSfuBindAuth 监听（on_sfu_bind） | `server/WebHook.cpp:858-885` |
| on_server_started / keepalive | `server/WebHook.cpp:249-264` / `:279-299` |
| 事件宏签名 | `src/Common/config.h:43,93-98,121` |
| `already publishing` 精确文本 | `webrtc/WebRtcTransport.cpp:2117` |
| 所有权 _owned | `src/Common/MediaSource.cpp:97-111` |
| MediaInfo vhost 归一化（IP/localhost→DEFAULT_VHOST） | `src/Common/MediaSource.cpp:583-634`（602-606） |
| RtcMedia/RtcSession::checkValid | `webrtc/Sdp.cpp:1340-1369` / `:1371-1394`（BUNDLE 1377） |
| answer 镜像 mid | `webrtc/Sdp.cpp:1916`（`answer_media.mid = offer_media.mid`） |
| rejected m-line 与 BUNDLE | `webrtc/Sdp.cpp:1619-1625, 1642-1650`；bundle-only→port 9：`:1691-1698` |
| getAnswerSdp 的 checkValid 时机 | `webrtc/WebRtcTransport.cpp:730-756`（738 offer、750 answer） |
| 测试 SDP helper | `tests/integration/test_webrtc_sfu.py:44-93`（make_sfu_offer 77-93） |
| count_log / source_switch 断言 | `tests/integration/test_webrtc_sfu.py:171-189` / `:297,302,308` |
| MediaServer 启停 | `test_webrtc_sfu.py:115-143`（-c/-t/--affinity/--log-dir）；`test_webrtc_sfu_dtls.py:283-303` |
| --rtsp-direct-proxy | `tests/integration/test_webrtc_sfu_dtls.py:236-238`（写 [rtsp] directProxy） |
| CI 步骤/paths | `.github/workflows/linux_webrtc_sfu.yml:56-103` / `:28-35` |
| [rtc] 配置 | `conf/config.ini:595-721`；键定义 `webrtc/WebRtcTransport.cpp:49-77` |
| [hook] 配置 | `conf/config.ini:299-378` |
| [http] rootPath/maxReqSize | `conf/config.ini:430` / `:416` |
| ice_servers 组装先例 | `webrtc/WebRtcSignalingSession.cpp:378-431` |
| CHECK→AssertFailedException | `src/Common/macros.h:36-38` |
| SockException::what() 原样返回 | `3rdpart/ZLToolKit/src/Network/Socket.h:73-114` |

---

## Risks and gotchas

1. **ticket 01 日志前缀**：测试数子串 `[seat=1] source_switch`（test_webrtc_sfu.py:297/302/308，
   只数 seat=1 但改一处就会全乱）。新行不能让这个子串出现次数变化——`[seat=1] source_switch (reconcile)`
   是 needle 的超串**会被计进去**，必须换排布（如 `[seat=1] reconcile source_switch ...`）或换词。
   且 `reconcileSeatLocked` 现签名拿不到 `seat_id`，两个调用点都能提供（365 的 `pr.first`、603 的
   `it->first`/`d.seat_id`）。
2. **error 匹配用子串**：`already publishing`、`not a sendable m-line`、hook 的 err 文本都经
   `AssertFailedException`/`SockException` 包装后进 `msg`，按子串匹配，别比全等。
3. **API 错误大多 HTTP 200**：`/index/api/webrtc*` 失败是 `{"code":-400/-500,...}` + HTTP 200；
   只有 `delete_webrtc` 用裸状态码（404/401）与纯文本 body、成功为空 body。
4. **delete/info/bind 不校验 secret**（无 CHECK_SECRET）；`getServerConfig` 要。Go 侧对媒体面的
   调用别依赖 secret 保护这三个接口（现状如此，不是笔误）。
5. **offer codec 必须命中服务端偏好**（preferredCodecA/V），否则 `matchMedia` 直接丢 m-line，
   answer 少 m-line 且 `checkValid` 会因 BUNDLE 组不齐抛错——lint 里把 codec 也算进 BAD_LAYOUT。
6. **maxReqSize**：默认 40960 装不下 9 人全满 offer（测试用 131072）。部署文档/启动校验要考虑。
7. **hook 响应形状是硬契约**：非 `{"code":0}`（且 code 必须是**整数**）会被记 auth failure 并按
   `retry` 重试刷日志；**拒绝信封按事件分两种**——`on_sfu_bind` 拒绝走 `err` 字段、外层仍 `code:0`
   （C++ 显式读 `obj["err"]`，`WebHook.cpp:876-884`）；`on_publish` 的回调**不读 `err`**
   （`WebHook.cpp:402-411` 只认 `parse_http_response` 装配的 err），同步闸门必须用整数非零 code
   （如 `{"code":-400,"msg":...}`）拒绝——这是唯一能阻断 transport 创建的形状，且整数非零 code 不
   触发重试（整数解析即清重试位）。
8. **vhost 归一化三处必须一致**：`MediaSource` 构造（MediaSource.cpp:81-84）、`vhostMatches`
   （WebRtcSfuTransport.cpp:48-56）、`MediaInfo::parse`（602-632）。Go 侧 `-zlm` 用 IP/localhost，
   否则全体座位 resolved=false 且查不出原因。
9. **绑定语义**：差量整表、未声明座位=空置、`rtp_id` 空则 stream 被忽略、bound/resolved 正交；
   resolved=false 不是失败，**不触发回滚**（spec 明文）。
10. **不要用注销事件等 takeover 的释放**：从没发媒体的成员没有 deregistration 事件；只有有界重试
    （100ms×2s）能收敛。
11. **ticket 01 不许改两个集成测试文件**；验收要求现有断言原样通过（含 dtls 的
    `--rtsp-direct-proxy 0`）。
12. **子模块配方**：gitee 不可达；`file://` + `protocol.file.allow=always` + `git -c` 内联 override
    是唯一干净路径（见 §9）。别跑 `git submodule sync`（会用 .gitmodules 覆盖 override）。
13. **`seats` 校验文本会被测试/Go 断言引用**（`unknown video_mid`、`not a sendable m-line`、
    `video_mid used by more than one seat` 等，WebRtcSfuTransport.cpp:526-550）——ticket 01 只加
    日志，不要顺手改这些文案。
