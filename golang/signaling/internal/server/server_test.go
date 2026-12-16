package server

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"net/http"
	"path/filepath"
)

// TestStaticHostingSameOrigin：前端目录与 WebSocket 端点同源对外，页面因此
// 不需要 CORS，也不需要第二个静态主机。
// TestStaticHostingSameOrigin: the front-end directory is served on the same
// origin as the WebSocket endpoint, so the page needs no CORS and no second
// static host.
func TestStaticHostingSameOrigin(t *testing.T) {
	www := t.TempDir()
	if err := os.WriteFile(filepath.Join(www, "index.html"), []byte("<h1>webroom</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, func(c *config.Config) { c.WWW = www })

	// 服务器同源上的静态文件。
	// Static file on the server's origin.
	resp, err := http.Get(ts.URL + "/index.html")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "webroom") {
		t.Fatalf("GET /index.html = %d %q, want 200 with the front-end content", resp.StatusCode, body)
	}

	// WebSocket 端点就在同一个源上应答。
	// The WebSocket endpoint answers on the very same origin.
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != "join_accept" {
		t.Fatalf("got %+v, want join_accept", acc)
	}
}

// TestRoutesDoNotShadowEachOther：即使存在同名静态文件，预留的 /ws 与
// /hook/* 路由也压得过静态文件处理器。几个 hook 端点应答媒体面的 JSON 信
// 封，/hook/ 子树的其余部分保持预留，后来的路由谁也撞不上谁。
// TestRoutesDoNotShadowEachOther: the reserved /ws and /hook/* routes win over
// the static file handler even when files with those names exist. The five
// hook endpoints answer the media plane's JSON envelope, and the rest of the
// /hook/ subtree stays reserved so a later route cannot collide with either.
func TestRoutesDoNotShadowEachOther(t *testing.T) {
	www := t.TempDir()
	if err := os.WriteFile(filepath.Join(www, "ws"), []byte("static-ws"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(www, "hook"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(www, "hook", "on_room_join"), []byte("static-hook"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, func(c *config.Config) { c.WWW = www })

	// /ws 是 WebSocket 端点，不是那个叫 ws 的静态文件。
	// /ws is the WebSocket endpoint, not the static file named ws.
	resp, err := http.Get(ts.URL + "/ws")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "static-ws") {
		t.Errorf("GET /ws served the static file: %q", body)
	}

	// /hook/on_room_join 是 hook 端点，不是同名静态文件：它应答媒体面的信封。
	// /hook/on_room_join is the hook endpoint, not the static file of the same
	// name: it answers the media plane's envelope.
	resp, err = http.Get(ts.URL + "/hook/on_room_join")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "static-hook") {
		t.Errorf("GET /hook/on_room_join served the static file: %q", body)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /hook/on_room_join = %d, want 200 (the hook endpoint)", resp.StatusCode)
	}

	// /hook/ 子树的其余部分保持预留，不从静态树出。
	// The rest of the /hook/ subtree stays reserved, not served from the
	// static tree.
	for _, path := range []string{"/hook/", "/hook/anything"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(body), "static-hook") {
			t.Errorf("GET %s served the static file: %q", path, body)
		}
		if resp.StatusCode == http.StatusOK {
			t.Errorf("GET %s = 200, want the reserved placeholder to refuse", path)
		}
	}
}

// TestFrontendAssetsRevalidate：前端页面带 Cache-Control: no-cache 送出，浏览
// 器每次加载都重新验证。修复沿用同名文件，按启发式缓存住一份旧 client.js 的
// 浏览器会让一整轮修复全部不可见、页面却照常入会——最坏的过期形态：能用，
// 但是旧的。
// TestFrontendAssetsRevalidate: the front-end pages are served with
// Cache-Control: no-cache so the browser revalidates them on every load. Fixes
// ride the same file names, and a browser that heuristically caches a stale
// client.js keeps a whole round of fixes invisible while the page joins fine —
// the worst kind of stale: working, but old.
func TestFrontendAssetsRevalidate(t *testing.T) {
	www := t.TempDir()
	for _, dir := range []string{"js", "css", "assets"} {
		if err := os.MkdirAll(filepath.Join(www, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"index.html":      "<h1>webroom</h1>",
		"js/client.js":    "var x = 1;",
		"css/style.css":   "body{}",
		"assets/logo.ico": "\x00\x01",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(www, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ts := newTestServer(t, func(c *config.Config) { c.WWW = www })

	// http.Get 会静默跟掉 301，先故意不跟：FileServer 把 /index.html 跳到 /，跳转响应
	// 本身也得贴 no-cache——只盖真身不盖跳转，等于给浏览器留一条缓存的岔路。
	// http.Get follows the 301 silently, so refuse to follow first: FileServer sends
	// /index.html to /, and the redirect response itself must carry no-cache — covering
	// only the destination leaves the browser a cached side road.
	noFollow := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := noFollow.Get(ts.URL + "/index.html")
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("GET /index.html = %d, want 301", resp.StatusCode)
	}
	// FileServer 的 localRedirect 发的是相对地址 "./"，浏览器对 /index.html 解析后落回 /。
	// FileServer's localRedirect emits the relative "./"; a browser resolves it against
	// /index.html and lands back on /.
	if got := resp.Header.Get("Location"); got != "./" {
		t.Errorf("GET /index.html Location = %q, want ./", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET /index.html (301) Cache-Control = %q, want no-cache", got)
	}

	for _, path := range []string{"/", "/js/client.js", "/css/style.css"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", path, got)
		}
	}

	// 其他资产不贴：中间件只管两轮之间会变的文本，二进制资源照旧。
	// Other assets are not tagged: the middleware covers only the text that
	// changes between rounds; binaries keep the default behaviour.
	resp, err = http.Get(ts.URL + "/assets/logo.ico")
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := resp.Header.Get("Cache-Control"); got != "" {
		t.Errorf("GET /assets/logo.ico Cache-Control = %q, want none", got)
	}
}
