#!/bin/sh
#
# 编译信令服务，二进制放到与 MediaServer 相同的目录，并在该目录还没有
# sigConf.ini 时放上一份。已有的 sigConf.ini 不覆盖。
#
# CMake 把 MediaServer 写到 release/${操作系统}/${编译类型}/（见仓库根
# CMakeLists.txt 的 OUTPUT_DIR）。第一次拷贝时，url 和 secret 从旁边那份
# config.ini 填入；没有那份文件就留空并警告，构建仍然成功。
#
# 用法：
#   ./build.sh            跟已有 MediaServer 走；两份都在时用较新的那份
#   ./build.sh Release    指定编译类型目录
#   ./build.sh Debug

set -eu

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO=$(CDPATH= cd -- "$SCRIPT_DIR" && git rev-parse --show-toplevel)
MODULE="$REPO/golang/webrtc_sfu"

os=$(uname -s | tr '[:upper:]' '[:lower:]')

# GNU stat 用 -c，BSD stat 用 -f。两边都试，取能用的那个。
mtime() {
    stat -c %Y "$1" 2>/dev/null || stat -f %m "$1"
}

# 选出与 MediaServer 相同的产物目录。
# 显式参数优先。否则在已有的 MediaServer 里取修改时间较新的那份所在目录，
# 这样不会把信令编进一份已经不用的 Debug/Release。一份都没有时用 Release，
# 与 CI 的 CMAKE_BUILD_TYPE 一致。
out_dir() {
    type=${1:-}
    case "$type" in
        '') ;;
        Debug|Release) printf '%s\n' "$REPO/release/$os/$type"; return ;;
        *) die "编译类型只能是 Debug 或 Release，得到 $type" ;;
    esac

    best=''
    best_m=0
    for type in Release Debug; do
        bin="$REPO/release/$os/$type/MediaServer"
        if [ -f "$bin" ]; then
            m=$(mtime "$bin")
            if [ "$m" -gt "$best_m" ]; then
                best="$REPO/release/$os/$type"
                best_m=$m
            fi
        fi
    done
    if [ -n "$best" ]; then
        printf '%s\n' "$best"
        return
    fi
    printf '%s\n' "$REPO/release/$os/Release"
}

# 只取指定段里的 key。config.ini 是 CRLF，段名比较前先去掉行尾 \r；值两侧
# 的空白也一并去掉，手改出的「secret=xxx 」不会把尾随空格带进 sigConf.ini。
# Reads one key from one section. config.ini is CRLF, so the trailing \r is
# stripped before the section name is compared; the value's surrounding
# whitespace is stripped too, so a hand-edited "secret=xxx " does not carry
# its trailing space into sigConf.ini.
ini_get() {
    file=$1
    section=$2
    key=$3
    awk -v section="$section" -v key="$key" '
        { sub(/\r$/, "") }
        /^[;#]/ { next }
        /^\[/ {
            in_section = ($0 == "[" section "]")
            next
        }
        in_section && index($0, key "=") == 1 {
            val = substr($0, length(key) + 2)
            gsub(/^[ \t]+|[ \t]+$/, "", val)
            print val
            exit
        }
    ' "$file"
}

# 目标还没有 sigConf.ini 时，从模板拷一份并填上 www、url、secret。
# 已存在则什么都不改，避免重建冲掉口令和 secret。
install_conf() {
    dest_dir=$1
    dest_ini="$dest_dir/sigConf.ini"
    if [ -f "$dest_ini" ]; then
        printf 'sigConf.ini unchanged: %s\n' "$dest_ini"
        return
    fi
    tmpl="$MODULE/conf/sigConf.ini"
    [ -f "$tmpl" ] || die "没有 $tmpl"

    www="$REPO/www/webrtc_sfu"
    url=""
    secret=""
    media="$dest_dir/config.ini"
    if [ ! -f "$media" ]; then
        printf 'warning: 没有 %s，sigConf.ini 的 url 和 secret 留空。启动前要填上。\n' "$media" >&2
    else
        port=$(ini_get "$media" http port)
        secret=$(ini_get "$media" api secret)
        if [ -n "$port" ]; then
            url="http://127.0.0.1:$port"
        else
            printf 'warning: %s 的 [http] port 为空，url 留空。\n' "$media" >&2
        fi
        if [ -z "$secret" ]; then
            printf 'warning: %s 的 [api] secret 为空，secret 留空。\n' "$media" >&2
        fi
    fi

    SFU_WWW="$www" SFU_URL="$url" SFU_SECRET="$secret" awk '
        { sub(/\r$/, ""); gsub(/^[ \t]+|[ \t]+$/, "") }
        /^\[/ { section = $0; print; next }
        section == "[signaling]" && index($0, "www=") == 1 { print "www=" ENVIRON["SFU_WWW"]; next }
        section == "[media]" && index($0, "url=") == 1 { print "url=" ENVIRON["SFU_URL"]; next }
        section == "[media]" && index($0, "secret=") == 1 { print "secret=" ENVIRON["SFU_SECRET"]; next }
        { print }
    ' "$tmpl" > "$dest_ini.tmp"
    mv "$dest_ini.tmp" "$dest_ini"
    printf 'sigConf.ini -> %s\n' "$dest_ini"
}

dest=$(out_dir "${1:-}")
mkdir -p "$dest"

(
    cd "$MODULE"
    go build -o "$dest/webrtc_sfu" .
)

printf 'webrtc_sfu -> %s\n' "$dest/webrtc_sfu"
install_conf "$dest"
if [ ! -f "$dest/MediaServer" ]; then
    printf 'note: %s 里还没有 MediaServer。先按仓库根的方式编一次媒体面。\n' "$dest" >&2
fi
