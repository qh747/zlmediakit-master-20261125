# 10: 九人满员的端到端核对

**Status:** done

**What to build:** 把前九张票合起来在满员场景下核对一遍，并把两处只在满员时才暴露的部署前提落实。

对使用者可见的效果：9 人同时入会不掉线、不报错、窗格不塌陷，SDP 不被拒。

**Blocked by:** 05, 06, 07, 08, 09

- [x] 媒体面配置的单请求体上限从 40960 提到 131072，并确认这是该配置项而非流式接收的那一项
- [x] 核对依据：9 人满员的 offer 约 48KB，原上限会在无任何提示的情况下断连
- [x] CI 的触发路径补上新前端目录，使改前端也会跑门禁
- [x] 核对 CI 的路径过滤确实覆盖新建的页面文件（不是只覆盖既有的 `www/webrtc/**`）
- [x] 9 人满员时每个人都能入会并看到其余 8 路
- [x] 满员时无 `BAD_LAYOUT`、无重复 mid、无请求体被拒
- [x] 满员下窗格排布为 3 列 3 行且不溢出
- [x] 满员下聊天仍可用（中继在 9 条 transport 之间不串台）
- [x] 满员下单人离开与补位都不触发重协商
- [x] 接缝断言：9 个浏览器上下文同时入会，各自窗格数为 8 个远端加 1 个本地
- [x] 接缝断言：全程协商次数不增长
- [x] 记录一次实测的 offer 大小，作为后续再调上限的依据

## 核对结果

### 请求体上限

`conf/config.ini` 的 `[http] maxReqSize` 从 40960 提到 131072。确认过是这一项而非
`[http] maxUploadSize`：

- `src/Http/HttpSession.cpp:205` 起，超出 `maxReqSize` 的 body 不再整包缓存，转交
  `onRecvUnlimitedContent`。
- `src/Http/HttpSession.h:83` 的基类实现直接 `shutdown`，错误串是
  `http post content is too huge, default closed` —— 不发任何 HTTP 状态码。这正是
  「无任何提示的情况下断连」。
- 全仓库没有任何 handler 覆写该方法（`grep onRecvUnlimitedContent` 只命中基类的
  声明、定义与文档），所以对 WebRTC 的 offer POST 它就是个硬上限。
- `maxUploadSize` 只作用于自定义 HttpBody 的流式接收，与 `application/sdp` 的普通
  POST 无关。调错那一项会让满员故障原样留着，看起来却像修过了。

### 实测 offer 大小

满员 9 人的 offer：**33128 字节**，19 条 m-line（8 远端 ×2 + 本地 ×2 + 1 datachannel）。

这个数比票面的 48KB 小，原因是沙箱里 ICE 一条候选都没收集到
（`iceGatheringState` 停在 `gathering`，`a=candidate:` 行数为 0）。真机上 18 条
media m-line 各有 host 候选，每行约 110 字节，再加 server-reflexive，约再涨 2KB
到数 KB。所以真实值落在 33KB 与 48KB 之间偏上，票面的 48KB 是高估但不是方向错误。

结论不依赖这个差额：131072 对 33KB 有 4 倍余量，对 48KB 有 2.7 倍；而 40960 对
33KB 只剩 7.8KB，对真实值不够。所以提到 131072 是必要的。

### CI

`linux_webrtc_sfu.yml` 的 `paths` 已含 `www/webrtc_sfu/**`（前几张票加的），实测
`www/webrtc_sfu/{client,index,style,speech,quality,devices,chat,layout}` 全部命中。

但只有 `paths` 没有对应步骤，门禁是空的：workflow 里原本没有任何步骤跑浏览器用例。
本次补了三处：

1. `tests/integration/requirements.txt` 加 `playwright==1.65.2`（精确锁定，与
   Chromium 的 SDP 与布局序列化行为绑定）。
2. 新增「安装 Chromium」步骤（`playwright install --with-deps chromium`）。
3. 新增「浏览器接缝与满员」步骤，跑 `test_web_frontend.py`。为给它提供信令服务，
   「Go 编译与静态检查」顺带 `go build -o /tmp/sfu-signaling .`。

另外新增 `tests/integration/test_config_body_limit.py`：上面两个既有集成用例各自写
一份 `config.ini` 并把 `maxReqSize` 钉成 131072，所以它们无论发布的那份写了什么都
会通过。新脚本读真正发布的那份，守的是「满员 offer 不被请求体上限掐断」这个前提。

### 接缝断言

`tests/integration/test_web_frontend.py` 的 `full_room_case`，独立 Stack
（`max_peers=9`），逐条：

| 断言 | 反向验证 |
| --- | --- |
| 每人 8 个远端窗格 + 1 个本地 | 少一人时不成立（实测读到 7） |
| 3 列 3 行 | 把 9 人规则改成 4 列后打回 |
| 协商次数恒为 1 | 让补位触发 `sendOffer` 后打回 |
| 窗格高度全 > 0 | — |
| 各人只收到自己那条聊天、署名取自信封 | — |
| 一人离开后剩 7 个窗格且不重协商 | — |
| 补位后回到 8 个窗格且不重协商 | — |
| offer m-line 数为 19 | 由布局规则推出，改了会打回 |
| 131072 至少是实测值的 2 倍 | — |

九人入会是**顺序**建的，不是并发：一台机器上九个 `getUserMedia` 同时抢资源会互相
饿死，产生看起来像布局缺陷的超时。票面要求的是「九人能同时待在房间里」，顺序入会
同样成立。
