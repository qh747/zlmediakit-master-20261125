# 测试

C++ 单测不建 DTLS，盖不住真实媒体通路。那部分在 Python 集成脚本里，并由 `linux_webrtc_sfu` 这条 workflow 守着。workflow 文件开头写了这个原因。`.github/workflows/linux_webrtc_sfu.yml:3`

下面的命令都从仓库根目录出发，除非写了要先 `cd`。

## C++

`tests/test_webrtc_sfu.cpp` 注册为 ctest 名 `test_webrtc_sfu`。它构造一份 9 人 offer，检查 m-line 数量、音频和视频条数、`sendonly` 与 `recvonly` 的条数，以及 `createAnswer` 是否按 mid 镜像并翻转方向。

```sh
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j"$(nproc)"
ctest --test-dir build --output-on-failure -R '^test_webrtc_sfu$'
```

没有编进 WebRTC 时，这个测试会被跳过。`linux.yml` 的 `ctest` 会带上它。`linux_webrtc_sfu.yml` 不跑 ctest。

## Go

在 `golang/webrtc_sfu` 下：

```sh
go test -race -timeout 300s ./...
```

这覆盖配置、日志、媒体面 HTTP 客户端、房间、Layout、SDP lint，以及信令事务。事务测试使用进程内的假媒体面，不需要 `MediaServer`。

端到端测试在没有 `ZLM_SFU_BINARY` 时跳过。指到一个真实的 `MediaServer` 才会跑。

```sh
ZLM_SFU_BINARY="$PWD/release/linux/Release/MediaServer" \
  go test -v -timeout 900s -run 'TestE2E' ./test/e2e
```

这组检查直连代理开关、后加入者能看见已在的人、迟到的发布者把 `resolved` 翻成 true、超过 `MaxPeers` 的入会被拒绝，以及 `on_sfu_join` 拒绝未登记的流。

单个包可以收窄，例如 `go test ./internal/sfu -run TestJoin`。

## Python

集成脚本不是 pytest。解释器是 `python3`。依赖在 `tests/integration/requirements.txt`。

```sh
python3 tests/integration/test_webrtc_sfu.py --server release/linux/Release/MediaServer
python3 tests/integration/test_webrtc_sfu_dtls.py --server release/linux/Release/MediaServer
python3 tests/integration/test_config_body_limit.py
```

`test_webrtc_sfu.py` 不建 DTLS。它检查 answer 镜像、bind 和 info 的声明语义、`resolved=false` 在发布前是成功、坏 offer 不会留下无法再入会的流，以及 `on_sfu_join` 拒绝时不创建 `MediaSource`。

`test_webrtc_sfu_dtls.py` 需要 `aiortc` 和 `av`。它检查 DTLS 之后座位上的包在增加、`close_stream` 清空座位且进程还在、迟到发布者跨线程挂上、换源时出现一句 `reconcile source_switch`。可选参数有 `--rtsp-direct-proxy`、`--dtls-timeout` 和 `--wait-seconds`。

`test_config_body_limit.py` 不启动服务器。它只读样本 `conf/config.ini`，确认 `maxReqSize` 是 `131072`，并且三条 hook URL 非空、指向 `:8080/hook/`。

浏览器套件需要 Playwright 和 Chromium。

```sh
python3 -m playwright install --with-deps chromium
python3 tests/integration/test_web_frontend.py \
  --media-server release/linux/Release/MediaServer \
  --signaling release/linux/Release/webrtc_sfu
```

它拉起真实的媒体面和信令服务，在 Chromium 里走进会议页。共享栈的 `max_peers` 是 2。另有 9 人满员和 3 人 Host 禁摄像头的独立栈。`--headful` 可以看见窗口。

## CI

`.github/workflows/linux_webrtc_sfu.yml` 在任意分支的 `push` 上跑，但只在这些路径变化时触发：`src/**`、`webrtc/**`、`server/**`、`tests/**`、`cmake/**`、`conf/config.ini`、`CMakeLists.txt`、`golang/webrtc_sfu/**`、`www/webrtc/**`、`www/webrtc_sfu/**`，以及这个 workflow 自己。`pull_request` 的 `opened`、`synchronize`、`reopened` 不过滤路径。

权限是 `contents: read`。任务在 `ubuntu-24.04` 上编译 Release 的 `MediaServer`，然后依次跑 `go build`、`go vet`、`go test -race`、带 `ZLM_SFU_BINARY` 的 `TestE2E`，再跑上面的三个 Python 脚本和浏览器套件。超时 30 分钟。

文档链接检查是另一条 workflow，`.github/workflows/docs.yml`。它不编译。触发范围见 [CI 触发矩阵](../../agents/ci.md)。

## 覆盖不到的地方

- `test_webrtc_sfu` 不断言 DataChannel、换源矫正或 DTLS。
- Go 的 `TestE2E` 把换源日志留给 `test_webrtc_sfu_dtls.py`，自己不断言那一行。
- 浏览器套件的共享栈是 2 人。9 人只在 `full_room_case` 里看 offer 的 m-line 数量和字节数，不把 9 路画面都播完。
- 没有一份提交进仓库的容量基准。人数、SDP 和队列的上限见 [排障与容量](operations.md)。
