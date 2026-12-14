#!/bin/sh
# fill_hooks 的可执行检查。不编译信令服务。
# Executable checks for fill_hooks. The signaling service is not built.
set -eu

script=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/build.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() { printf 'fail: %s\n' "$*" >&2; exit 1; }

write_media() {
    dir=$1
    cat > "$dir/config.ini" <<'EOF'
[http]
port=9090
[api]
secret=api-secret
[hook]
enable=0
on_sfu_join=
on_stream_changed=
on_server_started=
on_publish=keep-me
EOF
}

write_sig() {
    dir=$1
    addr=$2
    cat > "$dir/sigConf.ini" <<EOF
[http]
addr=$addr
[signaling]
www=/tmp/www
[media]
url=http://127.0.0.1:9090
secret=api-secret
[hook]
secret=
EOF
}

# 回环监听：三条空 URL 写成 127.0.0.1，不加查询串，enable=1。已有的 on_publish 不动。
# Loopback listen: three empty URLs become 127.0.0.1 with no query, enable=1.
# An existing on_publish stays.
loop=$tmp/loop
mkdir -p "$loop"
write_media "$loop"
write_sig "$loop" ":8080"
sh "$script" --fill-hooks "$loop" >/dev/null
join=$(awk -F= '/^on_sfu_join=/ { print substr($0, index($0, "=") + 1) }' "$loop/config.ini")
[ "$join" = "http://127.0.0.1:8080/hook/on_sfu_join" ] || fail "loop join URL = $join"
enable=$(awk -F= '/^enable=/ { print substr($0, index($0, "=") + 1); exit }' "$loop/config.ini")
[ "$enable" = "1" ] || fail "enable = $enable"
publish=$(awk -F= '/^on_publish=/ { print substr($0, index($0, "=") + 1) }' "$loop/config.ini")
[ "$publish" = "keep-me" ] || fail "on_publish changed to $publish"
sigsecret=$(awk -F= '/^secret=/ { v = substr($0, index($0, "=") + 1) } END { print v }' "$loop/sigConf.ini")
[ -z "$sigsecret" ] || fail "loopback generated a hook secret"

# 非回环：空 URL 带 hook_secret，sigConf 的空密钥被填上，www 和 api secret 不动。日志不含密钥。
# Non-loopback: empty URLs carry hook_secret, the empty sigConf secret is filled,
# www and the api secret stay, and the log does not contain the secret.
lan=$tmp/lan
mkdir -p "$lan"
write_media "$lan"
write_sig "$lan" "192.168.31.168:8080"
log=$(sh "$script" --fill-hooks "$lan")
hooksecret=$(awk '
    /^\[/ { section = $0 }
    section == "[hook]" && index($0, "secret=") == 1 {
        print substr($0, index($0, "=") + 1)
        exit
    }
' "$lan/sigConf.ini")
[ -n "$hooksecret" ] || fail "lan hook secret stayed empty"
case "$hooksecret" in
    *[!0-9a-fA-F]*|'') fail "lan hook secret is not hex: $hooksecret" ;;
esac
[ ${#hooksecret} -eq 32 ] || fail "lan hook secret length ${#hooksecret}"
case "$log" in
    *"$hooksecret"*) fail "build log printed the hook secret" ;;
esac
started=$(awk -F= '/^on_server_started=/ { print substr($0, index($0, "=") + 1) }' "$lan/config.ini")
want="http://192.168.31.168:8080/hook/on_server_started?hook_secret=$hooksecret"
[ "$started" = "$want" ] || fail "lan started URL = $started"
www=$(awk -F= '/^www=/ { print substr($0, index($0, "=") + 1) }' "$lan/sigConf.ini")
[ "$www" = "/tmp/www" ] || fail "www changed to $www"

# 已经写过的键不动，包括写错的 URL。
# A key that already has a value stays, including a wrong URL.
kept=$tmp/kept
mkdir -p "$kept"
write_media "$kept"
printf 'on_sfu_join=必配 http://bad\n' >> "$kept/config.ini"
# write_media 已经写了一条空的 on_sfu_join，这里换成写错的值。
# write_media already wrote an empty on_sfu_join; replace it with a wrong value.
awk 'BEGIN { done = 0 }
    /^on_sfu_join=/ && !done { print "on_sfu_join=必配 http://bad"; done = 1; next }
    { print }
' "$kept/config.ini" > "$kept/config.ini.tmp"
mv "$kept/config.ini.tmp" "$kept/config.ini"
write_sig "$kept" ":8080"
sh "$script" --fill-hooks "$kept" >/dev/null
bad=$(awk -F= '/^on_sfu_join=/ { print substr($0, index($0, "=") + 1); exit }' "$kept/config.ini")
[ "$bad" = "必配 http://bad" ] || fail "existing URL was rewritten: $bad"
changed=$(awk -F= '/^on_stream_changed=/ { print substr($0, index($0, "=") + 1) }' "$kept/config.ini")
[ "$changed" = "http://127.0.0.1:8080/hook/on_stream_changed" ] || fail "empty sibling not filled: $changed"

# 没有 config.ini：警告，退出码 0。
# No config.ini: a warning, exit code 0.
missing=$tmp/missing
mkdir -p "$missing"
write_sig "$missing" ":8080"
sh "$script" --fill-hooks "$missing" >/dev/null

printf 'fill_hooks_test ok\n'
