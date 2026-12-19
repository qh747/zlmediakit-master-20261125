// Package server 就是信令服务：WebSocket 端点、静态前端，以及驱动媒体面的
// 入会/离开/接管事务。Room 状态本身在 room 包里；本包把它与媒体面客户端、
// hook 端点组装到一起。
// Package server is the Signaling Service: the WebSocket endpoint, the static
// front end, and the join / leave / takeover transactions that drive the media
// plane. Room state itself lives in package room; this package composes it
// with the media-plane client and the hook endpoints.
package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// server 是信令服务本体：WebSocket 端点加静态前端，同源对外。
// server is the Signaling Service: the WebSocket endpoint plus the static
// front end, both on one origin.
type server struct {
	cfg   config.Config
	rooms *room.Registry
	media *media.Client

	// sessionsMu 守着 sessions、conns 与 draining。
	// sessions：seat_update 扇出的已注册 WS 投递目标，按 room_id+user_id
	// 索引。
	// conns：所有已完成升级、还没走完 cleanup 的 WebSocket，入没入会都算。
	// draining：drain 已开始，晚到的升级只关闭、不再服务。
	// sessionsMu guards sessions, conns, and draining.
	// sessions: the registered WS delivery targets for seat_update fan-out,
	// keyed by room_id + user_id.
	// conns: every upgraded WebSocket not yet through cleanup, joined or not.
	// draining: drain has started, so a late upgrade is closed instead of served.
	sessionsMu sync.Mutex
	sessions   map[string]*session
	conns      map[*session]struct{}
	connsWG    sync.WaitGroup
	draining   bool

	// gatesMu 守着 gates——按 room_id + user_id 的入会闸门。闸门只把同一个
	// user 的入会事务串起来，不参与任何其它锁序：先拿闸门、再进会话锁、
	// 最后才是注册表或房间注册表，与既有顺序一致。
	// gatesMu guards gates, the per room_id + user_id admission gates. A gate
	// only serializes admission for one user and takes no part in any other
	// lock order: gate first, then the session lock, then the registries —
	// the existing order, unchanged.
	gatesMu sync.Mutex
	gates   map[string]*joinGate

	// recordsMu 守着 records——Host 专属的预览 token 表。值带媒体面文件
	// 路径、发出预览的房间和惰性过期的截止时刻，读取路径凭后两者决定
	// 这条 token 还活不活着。浏览器拿到的只有 token。
	// recordsMu guards records, the Host-only preview tokens. The value
	// carries the media-plane file path, the Room the preview was issued
	// in, and the lazy-expiry deadline; the read path uses the latter two
	// to decide whether the token still lives. The browser is given only
	// the token.
	recordsMu sync.Mutex
	records   map[string]recordDownload

	// shareLocks 按 Room 分片串行化共享状态迁移后的整表重绑：停止/回滚的
	// 旧绑定不能落在后来开始的共享新绑定之后。分片固定，不随 Room 数增长。
	// shareLocks serializes whole-table rebinds after share state transitions
	// per Room shard: a stale stop/rollback bind must not land after a later
	// start's active bind. The shard count is fixed and does not grow with
	// the number of Rooms.
	shareLocks [64]sync.Mutex
}

// lockShare 拿到 roomID 所在分片的共享迁移锁，返回解锁函数。锁序是它先于
// session.mu、Registry 和 Room 锁；持有它时不能再反向拿锁进 session 或房间。
// lockShare takes the share-transition lock for roomID's shard and returns the
// unlock function. It is ordered before session.mu, Registry, and Room locks;
// nothing may acquire it while holding one of those.
func (s *server) lockShare(roomID string) func() {
	var h uint32 = 2166136261
	for i := 0; i < len(roomID); i++ {
		h ^= uint32(roomID[i])
		h *= 16777619
	}
	mu := &s.shareLocks[h%uint32(len(s.shareLocks))]
	mu.Lock()
	return mu.Unlock
}

func newServer(cfg config.Config) *server {
	return &server{
		cfg:      cfg,
		rooms:    room.NewRegistry(cfg.MaxPeers),
		media:    media.NewClient(cfg.ZLMURL, cfg.Secret),
		sessions: make(map[string]*session),
		conns:    make(map[*session]struct{}),
		records:  make(map[string]recordDownload),
		gates:    make(map[string]*joinGate),
	}
}

// handler 组装路由：
//
//   - /ws：        WebSocket 端点
//   - /hook/on_*： 媒体面的三个 hook 端点
//   - /hook/：     预留子树，其余一律拒绝
//   - /：          前端目录
//
// /ws 与 /hook/* 显式注册，同名静态文件既遮不住它们、也不会被它们遮住。
// handler assembles the routes:
//
//   - /ws:          the WebSocket endpoint
//   - /hook/on_*:   the three media-plane hook endpoints
//   - /hook/:       reserved subtree, refuses anything else
//   - /:            the front-end directory
//
// /ws and /hook/* are registered explicitly so they can never be shadowed by,
// or shadow, static files of the same name.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/hook/on_room_join", admitHook(s.cfg.HookSecret, s.handleHookRoomJoin))
	mux.HandleFunc("/hook/on_stream_changed", admitHook(s.cfg.HookSecret, s.handleHookStreamChanged))
	mux.HandleFunc("/hook/on_server_started", admitHook(s.cfg.HookSecret, s.handleHookServerStarted))
	mux.HandleFunc("/hook/", handleHookPlaceholder)
	mux.HandleFunc("/record/", s.handleRecordFile)
	mux.Handle("/", noCacheFileServer(http.Dir(s.cfg.WWW)))
	return mux
}

// noCacheFileServer 给静态前端套上「先验证再用」的缓存策略：页面与脚本打
// Cache-Control: no-cache 标，浏览器每次加载都拿 Last-Modified 复核，而不是
// 按启发式缓存端出一份旧副本。修复沿用同名文件，一份缓存住的旧 client.js
// 能正常入会、却让一整轮改动全部不可见——最坏的过期形态：能用，但是旧的。
// 二进制文件（图标之类）保持默认行为：它们不随修复轮次变化。
// noCacheFileServer wraps the static front end with a revalidation cache
// policy: the pages and scripts are tagged Cache-Control: no-cache, so the
// browser revalidates them against Last-Modified on every load instead of
// heuristically serving a stale copy. Fixes ride the same file names, and a
// cached stale client.js joins the meeting fine while an entire round of
// changes stays invisible — the worst kind of stale: working, but old.
// Binaries (icons and the like) keep the default behaviour: they do not
// change between rounds.
func noCacheFileServer(root http.FileSystem) http.Handler {
	fileServer := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isFrontendAsset(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

// isFrontendAsset 判断路径是不是会随修复轮次变化的文本前端文件之一。根路
// 径也算：http.FileServer 在那里送出 index.html，并把显式的 /index.html
// 301 重定向到 "./"，页面通常就以 "/" 到达，同样要打标。
// isFrontendAsset answers whether the path is one of the textual front-end
// files that change between rounds. The root counts: http.FileServer serves
// index.html there and 301-redirects the explicit /index.html to "./", so the
// page usually arrives under "/" and must be tagged all the same.
func isFrontendAsset(path string) bool {
	if path == "/" {
		return true
	}
	for _, suffix := range []string{".html", ".js", ".css"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

// handleHookPlaceholder 把 /hook/ 子树的其余部分留作保留：那里只有三个真
// hook 端点应答。
// handleHookPlaceholder keeps the rest of the /hook/ subtree reserved: only
// the three real hook endpoints answer there.
func handleHookPlaceholder(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

var wsUpgrader = websocket.Upgrader{}

func (s *server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		// 升级失败时 Upgrade 自己已经应答过 HTTP 请求了。
		// Upgrade has already answered the HTTP request on failure.
		return
	}

	logger.Infof("ws connected %s", conn.RemoteAddr())
	sess := &session{conn: conn, srv: s, outbox: newOutbox(outboxLimit)}
	if !s.track(sess) {
		conn.Close()
		logger.Infof("ws rejected during shutdown %s", conn.RemoteAddr())
		return
	}

	go sess.drainOutbox()
	sess.run()
}

// shutdownTimeout 限制主动退出的等待。媒体面的每次 HTTP 调用现在都带自己的
// 预算（控制面 10s、下载 300s），预算可以比这段等待长，所以退出仍要在这条
// 线上截止：到点放弃剩余会话，进程照常结束。
// shutdownTimeout bounds an intentional stop. Every media-plane HTTP call
// carries its own budget now (10s control, 300s download), and those budgets
// can outlast this wait, so shutdown still cuts here: at the deadline the
// remaining sessions are abandoned and the process exits.
const shutdownTimeout = 5 * time.Second

// readHeaderTimeout 给两个监听兜底：连接建立后十秒内没把 HTTP 头读完就断开，
// 慢速滴水的攻击占不住连接。WebSocket 升级只读一次头部，升级之后连接已被
// 接管，不再受这个超时影响。
// readHeaderTimeout bounds both listeners: a connection that has not finished
// reading its HTTP headers within ten seconds is dropped, so a slow-drip
// attacker cannot hold one open. The WebSocket upgrade reads exactly one
// header set; after it the connection is hijacked and no longer subject to
// this timeout.
const readHeaderTimeout = 10 * time.Second

// idleTimeout 是同一连接上两次请求之间的上限：75 秒没有下一个请求就断开，
// keep-alive 不再无限期挂着。取值与 read_timeout_sec 的默认值同值（config 包
// 的 defaultReadTimeout = 75），两处改一处时记得一起看。
// idleTimeout bounds the gap between two requests on one connection: 75
// seconds without the next one closes it, so a keep-alive no longer hangs
// around forever. The value matches read_timeout_sec's default
// (defaultReadTimeout = 75 in the config package); change one and re-check
// the other.
const idleTimeout = 75 * time.Second

// Serve 启动服务并阻塞，直到监听失败，或收到 SIGINT / SIGTERM 后完成退出。
// 退出会关掉仍活着的 WebSocket，让每条连接自己的 cleanup 走 eager leave。
// Serve starts the service and blocks until a listener fails or SIGINT /
// SIGTERM starts shutdown. Shutdown closes live WebSockets so each
// connection's own cleanup runs eager leave.
func Serve(cfg config.Config) error {
	return serve(cfg, nil)
}

// serve 是可注入信号源的 Serve。sigs 为 nil 时装 SIGINT 与 SIGTERM；测试传
// 一个 channel 进来，进程就永远不会被信号打到。
// serve is Serve with an injectable signal source. A nil sigs installs
// SIGINT and SIGTERM. Tests pass a channel so they never signal the process.
func serve(cfg config.Config, sigs <-chan os.Signal) error {
	s := newServer(cfg)

	h := s.handler()
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	var tlsSrv *http.Server
	errCh := make(chan error, 2)
	go func() {
		errCh <- httpSrv.ListenAndServe()
	}()
	if cfg.SSLAddr != "" {
		tlsSrv = &http.Server{
			Addr:              cfg.SSLAddr,
			Handler:           h,
			ReadHeaderTimeout: readHeaderTimeout,
			IdleTimeout:       idleTimeout,
		}
		go func() {
			errCh <- tlsSrv.ListenAndServeTLS(cfg.SSLPem, cfg.SSLPem)
		}()
	}

	if sigs == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		sigs = ch
		defer signal.Stop(ch)
	}

	select {
	case err := <-errCh:
		return err
	case <-sigs:
	}

	// 第二个信号立即退出。shutdown 自己跑完时经 done 让监听者退场，单个信号
	// 不会把它泄漏在后台。
	// The second signal exits immediately. done lets the watcher go away when
	// shutdown finishes on its own, so a single signal does not leak it.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sigs:
			logger.Errorf("shutdown: second signal, exiting")
			os.Exit(0)
		case <-done:
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	s.shutdown(ctx, httpSrv, tlsSrv)
	return nil
}

// shutdown 在同一个截止时刻停掉监听并排空活着的 WebSocket。
// http.Server.Shutdown 不会等被接管的 WebSocket，跑 leave 的是 drain。
// shutdown stops listeners and drains live WebSockets on the same deadline.
// http.Server.Shutdown does not wait for hijacked WebSockets, so drain is
// what runs leave.
func (s *server) shutdown(ctx context.Context, servers ...*http.Server) {
	var wg sync.WaitGroup
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		wg.Add(1)
		go func(srv *http.Server) {
			defer wg.Done()
			if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
				logger.Errorf("shutdown: http: %v", err)
			}
		}(srv)
	}
	s.drain(ctx)
	wg.Wait()
}

// track 登记一条已升级的会话。drain 开始后返回 false；调用方关掉那条连接，
// 不为它服务。
// track registers an upgraded session. It reports false once drain has
// started; the caller closes that connection and does not serve it.
func (s *server) track(sess *session) bool {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if s.draining {
		return false
	}

	s.conns[sess] = struct{}{}
	s.connsWG.Add(1)
	return true
}

// untrack 摘掉一条 cleanup 已完成的会话。没登记过的会话是空操作，重复的
// cleanup 不会把 WaitGroup 弄失衡。
// untrack drops a session whose cleanup has finished. A session that was
// never tracked is a no-op, so a double cleanup cannot unbalance the WaitGroup.
func (s *server) untrack(sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if _, ok := s.conns[sess]; !ok {
		return
	}

	delete(s.conns, sess)
	s.connsWG.Done()
}

// drain 关掉所有活着的 WebSocket，等每个 cleanup 跑完，或等到 ctx 结束。关
// socket 让那条会话的读循环解除阻塞；leave 在那边跑，不在调用方这边跑。
// drain closes every live WebSocket and waits until each cleanup has
// finished, or until ctx ends. Closing the socket unblocks that session's
// read loop; leave runs there, not on the caller.
func (s *server) drain(ctx context.Context) {
	s.sessionsMu.Lock()
	s.draining = true
	conns := make([]*session, 0, len(s.conns))
	for sess := range s.conns {
		conns = append(conns, sess)
	}
	s.sessionsMu.Unlock()

	for _, sess := range conns {
		sess.conn.Close()
	}

	finished := make(chan struct{})
	go func() {
		s.connsWG.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		logger.Infof("shutdown: sessions closed")
	case <-ctx.Done():
		logger.Errorf("shutdown: deadline exceeded, abandoning remaining sessions")
	}
}

// NewHandler 返回服务的 http.Handler，供需要在已绑定 listener 上起服务的调用方
// 使用（E2E 测试要拿到真实端口）。它不暴露 server 结构体本身。
// NewHandler exposes the handler without exposing the server struct.
func NewHandler(cfg config.Config) http.Handler {
	return newServer(cfg).handler()
}
