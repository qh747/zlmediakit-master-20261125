#!/bin/sh
#
# 编译信令服务，二进制放到与 MediaServer 相同的目录，并在该目录还没有
# sigConf.ini 时放上一份。已有的 sigConf.ini 不覆盖 www、url、secret。
# 旁边的 config.ini 里，三条会议 hook 仍为空的 URL 会被填上，一律带经过百分号
# 编码的 hook_secret；已经写过的 URL 不动。
# 只要这三条里还有空的，并且 http.addr 有端口，[hook] enable 写成 1，原来的 0
# 也会被盖掉。三条都有值，或没有 config.ini、没有 sigConf.ini、http.addr 没有
# 端口时，enable 保持原样。hook secret 仍为空时，只补这一把密钥。
# An existing sigConf.ini keeps www, url, and the api secret.
# Empty meeting-hook URLs in the neighboring config.ini are filled, always
# carrying a percent-encoded hook_secret; a URL that already has a value is
# left alone. If any of those three is still empty and http.addr has a port,
# [hook] enable is set to
# 1, including over a previous 0. When all three URLs are set, or config.ini or
# sigConf.ini is missing, or http.addr has no port, enable is left as it is. A
# hook secret that is still empty gets only that one key filled in.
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
MODULE="$REPO/golang/signaling"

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

    www="$REPO/www/webroom"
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

    webroom_WWW="$www" webroom_URL="$url" webroom_SECRET="$secret" awk '
        { sub(/\r$/, ""); gsub(/^[ \t]+|[ \t]+$/, "") }
        /^\[/ { section = $0; print; next }
        section == "[signaling]" && index($0, "www=") == 1 { print "www=" ENVIRON["webroom_WWW"]; next }
        section == "[media]" && index($0, "url=") == 1 { print "url=" ENVIRON["webroom_URL"]; next }
        section == "[media]" && index($0, "secret=") == 1 { print "secret=" ENVIRON["webroom_SECRET"]; next }
        { print }
    ' "$tmpl" > "$dest_ini.tmp"
    mv "$dest_ini.tmp" "$dest_ini"
    printf 'sigConf.ini -> %s\n' "$dest_ini"
}

# ini_set 改一段里的一个键。键还没有就补在该段末尾；段也没有就接到文件末尾。
# 行尾的 CR 留着。值经环境变量传入，避免密钥里的字符被 shell 再展开。
# ini_set replaces one key in one section. A missing key is added at the end of
# the section; a missing section is appended. A trailing CR stays. The value
# arrives through the environment so a secret is not expanded again by the shell.
ini_set() {
    file=$1
    webroom_SECTION=$2 webroom_KEY=$3 webroom_VAL=$4 awk '
        BEGIN {
            section = ENVIRON["webroom_SECTION"]
            key = ENVIRON["webroom_KEY"]
            val = ENVIRON["webroom_VAL"]
        }
        {
            raw = $0
            sub(/\r$/, "", raw)
            cr = ($0 ~ /\r$/) ? "\r" : ""
            if (raw ~ /^\[/) {
                if (in_section && !found) {
                    printf "%s=%s%s\n", key, val, cr
                    found = 1
                }
                in_section = (raw == "[" section "]")
                print
                next
            }
            if (in_section && index(raw, key "=") == 1) {
                printf "%s=%s%s\n", key, val, cr
                found = 1
                next
            }
            print
        }
        END {
            if (found) {
                exit
            }
            if (!in_section) {
                printf "\n[%s]\n", section
            }
            printf "%s=%s\n", key, val
        }
    ' "$file" > "$file.tmp"
    mv "$file.tmp" "$file"
}

# urlencode 把查询参数值编成百分号形式。字母、数字和 - . _ ~ 原样留下，其余
# 字节写成 %XX。生成的 hex 密钥编码前后相同。值经标准输入按字节读，避免密钥
# 里的字符被 shell 再展开。
# urlencode percent-encodes a query value. Letters, digits, and - . _ ~ stay;
# every other byte becomes %XX. A generated hex secret is unchanged. The value
# is read as bytes on stdin so the shell does not expand characters in the secret.
urlencode() {
    printf '%s' "$1" | LC_ALL=C od -An -tu1 -v | awk '
        {
            for (i = 1; i <= NF; i++) {
                b = $i + 0
                if ((b >= 48 && b <= 57) || (b >= 65 && b <= 90) ||
                    (b >= 97 && b <= 122) || b == 45 || b == 46 ||
                    b == 95 || b == 126)
                    printf "%c", b
                else
                    printf "%%%02X", b
            }
        }
    '
}

# fill_hooks 只填 config.ini 里仍为空的三条会议 hook URL，已经写过的 URL 不动。
# 只要这三条里还有空的，并且 http.addr 有端口，[hook] enable 写成 1，原来的 0
# 也会被盖掉。三条都有值，或没有 config.ini、没有 sigConf.ini、http.addr 没有
# 端口时，enable 保持原样，函数直接返回。主机和端口来自旁边 sigConf.ini 的
# http.addr。回环或未写主机时用 127.0.0.1。hook_secret 一律带上：密钥还空着就
# 生成一把，只写入这个空键，回环和其它地址拼的是同一把。拼进 URL 之前先做
# 百分号编码，手填密钥里的 &、+、空格才不会把查询串拆坏。构建日志不打印密钥。
# 没有 config.ini 就警告并跳过，enable 也不动。
# fill_hooks fills only the three meeting-hook URLs that are still empty; a URL
# that already has a value is left alone. If any of those three is still empty
# and http.addr has a port, [hook] enable is set to 1, including over a
# previous 0. When all three are set, or config.ini or sigConf.ini is missing,
# or http.addr has no port, enable is left as it is and the function returns.
# Host and port come from the neighboring sigConf.ini http.addr. Loopback, or
# an empty host, uses 127.0.0.1. hook_secret is always carried: an empty secret
# is generated and written into that empty key, and loopback and other
# addresses are filled with the same one. The value is percent-encoded before
# it is appended, so a hand-written secret containing &, +, or spaces cannot
# break the query string. The build log does not print the secret. A missing
# config.ini warns and skips, and enable is left as it is.
fill_hooks() {
    dest_dir=$1
    media="$dest_dir/config.ini"
    sig="$dest_dir/sigConf.ini"
    if [ ! -f "$media" ]; then
        printf 'warning: 没有 %s，会议 hook 不填。\n' "$media" >&2
        return 0
    fi
    if [ ! -f "$sig" ]; then
        printf 'warning: 没有 %s，会议 hook 不填。\n' "$sig" >&2
        return 0
    fi

    join=$(ini_get "$media" hook on_room_join)
    changed=$(ini_get "$media" hook on_stream_changed)
    started=$(ini_get "$media" hook on_server_started)
    if [ -n "$join" ] && [ -n "$changed" ] && [ -n "$started" ]; then
        printf 'hook URLs unchanged: %s\n' "$media"
        return 0
    fi

    addr=$(ini_get "$sig" http addr)
    host=${addr%:*}
    port=${addr##*:}
    case "$port" in
        ''|*[!0-9]*)
            printf 'warning: %s 的 http.addr %s 没有端口，会议 hook 不填。\n' "$sig" "$addr" >&2
            return 0
            ;;
    esac
    case "$host" in
        ''|127.0.0.1|localhost|::1|'[::1]')
            url_host=127.0.0.1
            ;;
        *)
            url_host=$host
            ;;
    esac

    secret=$(ini_get "$sig" hook secret)
    if [ -z "$secret" ]; then
        secret=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
        ini_set "$sig" hook secret "$secret"
    fi
    query="?hook_secret=$(urlencode "$secret")"

    if [ -z "$join" ]; then
        ini_set "$media" hook on_room_join "http://$url_host:$port/hook/on_room_join$query"
    fi
    if [ -z "$changed" ]; then
        ini_set "$media" hook on_stream_changed "http://$url_host:$port/hook/on_stream_changed$query"
    fi
    if [ -z "$started" ]; then
        ini_set "$media" hook on_server_started "http://$url_host:$port/hook/on_server_started$query"
    fi
    ini_set "$media" hook enable 1
    printf 'hook URLs filled: %s\n' "$media"
}

dest=$(out_dir "${1:-}")
mkdir -p "$dest"

(
    cd "$MODULE"
    go build -o "$dest/signaling" .
)

printf 'signaling -> %s\n' "$dest/signaling"
install_conf "$dest"
fill_hooks "$dest"
if [ ! -f "$dest/MediaServer" ]; then
    printf 'note: %s 里还没有 MediaServer。先按仓库根的方式编一次媒体面。\n' "$dest" >&2
fi
