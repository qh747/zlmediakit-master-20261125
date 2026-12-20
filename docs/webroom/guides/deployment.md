# 部署

先有媒体面，再有信令服务。浏览器只打开信令服务。两边的 hook 和 secret 必须互相指到对方。

## 编译媒体面

WebRTC 默认打开。没有 OpenSSL 或 libsrtp 时 CMake 会关掉它。仓库根目录：

```sh
git submodule update --init --recursive
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j"$(nproc)"
```

gitee 上的子模块不可达时，先按 [验证编译](../../agents/verify-build.md) 换源。产物是 `release/linux/Release/MediaServer`。Debug 或不指定类型时目录名是 `Debug`。CMake 会把 `conf/config.ini`、`www` 和 `default.pem` 拷进这个目录。

## 编译信令服务

模块路径是 `github.com/qh747/zlmediakit-master-20261125/golang/signaling`，Go 1.23。

```sh
golang/signaling/scripts/build.sh Release
```

不带参数时，脚本跟着较新的那份 `MediaServer` 走。二进制写到 `release/<os>/<type>/signaling`。该目录还没有 `sigConf.ini` 时，脚本从 `golang/signaling/conf/sigConf.ini` 拷一份，并用旁边 `config.ini` 的 `[http] port` 和 `[api] secret` 填上 `media.url` 与 `media.secret`。已有的 `sigConf.ini` 不改 www、`media.url`、`media.secret`。旁边 `config.ini` 里仍为空的三条会议 hook URL 会被填上，已经写过的 URL 不动。只要这三条里还有空的，并且 `http.addr` 有端口，`[hook] enable` 写成 `1`，原来的 `0` 也会被盖掉。三条都有值，或没有 `config.ini`、没有 `sigConf.ini`、`http.addr` 没有端口时，`enable` 保持原样。`[hook] secret` 仍为空时，只补这一把密钥，URL 一律带上它的百分号编码。

启动参数只有 `-c`。见 [ADR 0006](../../adr/0006-signaling-config-file.md)。

```sh
golang/signaling/scripts/run.sh
golang/signaling/scripts/run.sh -c /etc/sigConf.ini
```

不带 `-c` 时读可执行文件旁边的 `sigConf.ini`。文件里的相对路径也相对可执行文件所在目录解析。

## sigConf.ini

模板在 `golang/signaling/conf/sigConf.ini`。

| 节和键 | 模板值 | 约束 |
| --- | --- | --- |
| `http.addr` | `:8080` | 非空的 `host:port`。页面、`/ws`、hook、`/record/` 都在这里 |
| `http.ssl_addr` | `:8443` | 留空则不起 HTTPS |
| `http.ssl_pem` | `default.pem` | HTTPS 打开时必须能载入 |
| `signaling.www` | 空。`build.sh` 第一次拷贝时填 `www/webroom` | 必须是已存在的目录 |
| `signaling.max_peers` | `9` | 整数，闭区间 2 到 9 |
| `signaling.read_timeout_sec` | `75` | 至少 1 秒 |
| `media.url` | 空。`build.sh` 填 `http://127.0.0.1:<port>` | 绝对的 `http` 或 `https`。主机只能是 IP 或 `localhost` |
| `media.secret` | 空。`build.sh` 从 `[api] secret` 填入 | 非空 |
| `hook.secret` | 空。三条 hook URL 仍为空时 `build.sh` 会生成一把写回（不打印）；三条 URL 已被填过的部署按「已设值不碰」原样保留 | 可空。留空则只有回环能调用 hook。配上之后，非回环来源要在三条 hook URL 上带查询参数 `hook_secret`，值为这里的百分号编码。回环仍可不带 |
| `log.level` | `1` | 0 Trace 到 4 Error |
| `log.dir` | `log/signaling` | 不要和 MediaServer 的 `log/` 混用 |
| `log.max_day` | `7` | 至少 1 |
| `log.file_max_count` | `100` | 至少 1 |
| `log.file_max_size` | `256` | 单位 MB，至少 1 |

`[signaling] room_password` 如果还留在旧文件里，加载时忽略，不挡入会。

## config.ini 里和会议有关的项

媒体面实际读的是 `release/<os>/<type>/config.ini`，除非启动时用 `-c` 指到别处。改仓库里的 `conf/config.ini` 之后要重新配置那份运行副本。

样本里 `[hook] enable` 是 `0`，`on_room_join`、`on_stream_changed`、`on_server_started` 留空。非会议部署打开 hook 开关时因此不会向本机 8080 发请求。会议部署必须在运行副本里做成下表的必配：`enable=1`，三条 URL 都要写上，并带上 `hook_secret`。主机和端口跟信令的 `http.addr` 走。同机模板是 `127.0.0.1:8080`，分机时 URL 指向信令主机。`build.sh` 代填时两条路都自动带上 `hook_secret=<hook.secret 的百分号编码>`。手写这三条 URL 时同样要编码，信令按解码后的值与配置里的明文比较。缺一条时入会协议仍能对上，远端窗格或重启后的房间对不上。

| 键 | 样本 | 会议里的作用 |
| --- | --- | --- |
| `[hook] enable` | `0` | 必改为 `1`。为 `0` 时不发 `on_room_join`，入会不做 HTTP 鉴权 |
| `on_room_join` | 空 | 必配 `http://127.0.0.1:8080/hook/on_room_join?hook_secret=<hook.secret 的百分号编码>`。分机把主机换成信令主机。入会鉴权 |
| `on_stream_changed` | 空 | 必配 `http://127.0.0.1:8080/hook/on_stream_changed?hook_secret=<hook.secret 的百分号编码>`。翻转 `resolved`。留空则座位一直 `resolved=false` |
| `on_server_started` | 空 | 必配 `http://127.0.0.1:8080/hook/on_server_started?hook_secret=<hook.secret 的百分号编码>`。媒体面重启后让信令服务清空房间 |
| `[http] maxReqSize` | `131072` | offer 正文的缓冲上限。超过则连接被关掉，没有 HTTP 错误。满员 offer 大约几十 KB，旧的 `40960` 会把 9 人入会掐断。`conf/config.ini:422` |
| `[api] secret` | 样本里有一把 | `webRoomBinding`、`startRecord`、`stopRecord` 要它。必须和 `sigConf.ini` 的 `media.secret` 相同 |
| `[rtc] datachannel_echo` | `1` | `type=room` 不读这个开关。会议 DataChannel 走房间中继 |
| `[rtsp] directProxy` | `1` | `0` 时上行源的环不走同一条写路径。座位仍按全局 RTSP 表查找。见 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md) |

`[shell] maxReqSize` 是 telnet 缓冲，和 HTTP 的不是同一个键。

接口字段见 [媒体面接口](../reference/media-plane-api.md)。

## hook 来源

`[hook] secret` 留空时，服务端对三个 hook 只接受本机回环（`127.0.0.1`、`::1`）。其余来源一律 403，且什么都不发生：房间不清空、`resolved` 不翻转、入会闸门不被咨询。这个空键状态在 `build.sh` 跑过一次后就不会再出现：它会把密钥生成写回。信令服务和反向代理在同一台机器上时，媒体面连到的是代理，请求的 `RemoteAddr` 仍是回环，这些 hook 按回环免密。

`[hook] secret` 是一把 **Hook secret**，三条 URL 带上同一个查询参数 `hook_secret`，值是这把密钥的百分号编码。非回环来源必须带对；回环仍可不带，带错也放行。同机若把 URL 写成局域网地址，来源不是回环，同样要带这把密钥。它和 `media.secret`、房间口令、传输 token 都分开。媒体面 hook 失败日志会打出完整 URL，密钥会进那份日志。跨不可信网络时 hook URL 用 https。

hook 正文的上限是 131072 字节，与媒体面 `[http] maxReqSize` 同值，超限的请求同样不改变任何状态。取舍见 [ADR 0013](../../adr/0013-webroom-hook-secret.md)。正文限长仍以 [ADR 0012](../../adr/0012-webroom-hook-loopback-auth.md) 为准。

`http.ssl_addr` 打开 HTTPS 时，公网部署必须换上真实的证书与私钥。仓库根目录的 `default.pem` 是公开的演示密钥，直接拿来对外服务等于没有加密。

## 启动顺序

1. 产物目录已有 `config.ini` 时，`build.sh` 会给仍为空的 `on_room_join`、`on_stream_changed`、`on_server_started` 填上指向 `sigConf.ini` `http.addr` 的 URL，三条都带上 `hook_secret`。这三条里已经写过的 URL 不动。只要还有一条是空的，并且 `http.addr` 有端口，`[hook] enable` 写成 `1`，包括覆盖原来的 `0`。三条都已有值，或没有 `config.ini`、没有 `sigConf.ini`、`http.addr` 没有端口时，`enable` 保持原样。样本 `conf/config.ini` 留空，不会代填。`[hook] secret` 为空时，脚本生成一把并写进这个空键，再把百分号编码后的值拼进三条 URL。同时核对 `sigConf.ini` 里手改过的项。
2. 启动 `MediaServer`。
3. 启动 `signaling`。日志里应有 `signaling started`，以及 `http`、`zlm`、`www`、`max_peers`。
4. 浏览器打开 `http://<signaling addr>/`。模板是 `http://127.0.0.1:8080/`。

媒体面的 hook 指回信令的 `addr`。信令的 `media.url` 指回媒体面的 `[http] port`。页面、`/ws` 和 `/record/` 必须是同一个源，邀请链接和预览才不会跨源。

## 怎样算起来了

用两个不同的用户名和同一口令打开两次。第二个人应出现在第一个人的 Tile 上。信令日志里有 `accepted`。媒体面在对方还没推流时，bind 回显可以是 `bound=true` 且 `resolved=false`。对方的流登记之后，`seat_update` 里的 `resolved` 变为 true。

只想检查二进制和链接，不开会，用 [测试](testing.md) 里的 Go 单测和 `test_webroom.py`。
