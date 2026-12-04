# 信令服务只从 sigConf.ini 读配置

信令服务的监听地址、证书、媒体面 URL、secret、座位数、读超时和日志都写在可执行文件旁的 `sigConf.ini`，启动参数只剩 `-c`。环境变量和单项 flag 不再覆盖。两套来源会让脚本和进程各持一份，secret 对不齐时没有单一地方可看。入会口令不在这份文件里，见 ADR-0008。

## Considered Options

- **ini 为底，flag 和环境变量覆盖**：容器改一项方便，但和脚本里再写一遍是同一项配置的两个主人。否决。
- **secret 或 url 为空时，启动再读媒体面 config.ini**：secret 只有一处，但信令配置不再是完整的启动说明。否决。第一次 `build.sh` 拷贝时从旁边的 `config.ini` 填入 url 和 secret，之后以 `sigConf.ini` 为准，重建不覆盖。

## Consequences

- 改媒体面 secret 或 HTTP 端口后，要同时改 `sigConf.ini`，否则信令调用媒体面失败。
- 容器不能再用同名环境变量改单项；改这份配置文件。
- 入会口令不再由这份 ini 的 `room_password` 把门。它归房间，见 ADR-0008。ini 仍是其余启动项的唯一来源。
