#!/bin/sh
#
# 启动 build.sh 生成的信令服务。
#
# 配置在可执行文件旁的 sigConf.ini。用 -c 换成另一份。
# 监听地址、secret、座位数、口令、日志都写在那份文件里，不在这个脚本里。

set -eu

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
    cat <<'EOF'
用法: run.sh [-c 配置文件]

启动 build.sh 生成的信令服务。默认读取可执行文件旁边的 sigConf.ini。

选项:
  -c FILE                 配置文件。相对路径相对当前工作目录
  -h, --help              显示这份说明并退出

示例:
  ./run.sh
  ./run.sh -c /etc/sigConf.ini
EOF
}

take() {
    flag=$1
    shift
    [ $# -gt 0 ] || die "$flag 需要一个值"
    printf '%s' "$1"
}

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO=$(CDPATH= cd -- "$SCRIPT_DIR" && git rev-parse --show-toplevel)

os=$(uname -s | tr '[:upper:]' '[:lower:]')

mtime() {
    stat -c %Y "$1" 2>/dev/null || stat -f %m "$1"
}

# 与 build.sh 同一条选择规则：已有 MediaServer 里较新的那份所在目录。
out_dir() {
    best=''
    best_m=0
    found=0
    for type in Release Debug; do
        dir="$REPO/release/$os/$type"
        bin="$dir/MediaServer"
        if [ -f "$bin" ]; then
            found=1
            m=$(mtime "$bin")
            if [ "$m" -gt "$best_m" ]; then
                best=$dir
                best_m=$m
            fi
        fi
    done
    if [ "$found" -eq 1 ]; then
        printf '%s\n' "$best"
        return
    fi
    if [ -f "$REPO/release/$os/Release/webrtc_sfu" ]; then
        printf '%s\n' "$REPO/release/$os/Release"
        return
    fi
    die "找不到 MediaServer，也找不到 release/$os/Release/webrtc_sfu。先编译媒体面，再运行 build.sh"
}

CONFIG=""
while [ $# -gt 0 ]; do
    case "$1" in
        -h|--help|-help) usage; exit 0 ;;
        -c|--c) shift; CONFIG=$(take -c "$@"); shift ;;
        -c=*|--c=*) CONFIG=${1#*=}; shift ;;
        *) die "未知参数 $1。配置写在 sigConf.ini 里，用 -c 指定文件" ;;
    esac
done

dest=$(out_dir)
bin="$dest/webrtc_sfu"
if [ -z "$CONFIG" ]; then
    CONFIG="$dest/sigConf.ini"
fi

[ -x "$bin" ] || [ -f "$bin" ] || die "没有 $bin。先运行 $(dirname -- "$0")/build.sh"
[ -f "$CONFIG" ] || die "没有 $CONFIG。先运行 build.sh，或用 -c 指定一份已填好的 sigConf.ini"

printf 'webrtc_sfu %s\n' "$bin"
printf '  config %s\n' "$CONFIG"
exec "$bin" -c "$CONFIG"
