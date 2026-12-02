// Package sfu is the Signaling Service: the WebSocket endpoint, the static
// front end, and the join / leave / takeover transactions that drive the media
// plane. Room state itself lives in package room; this package composes it
// with the media-plane client and the hook endpoints.
package sfu

import (
	"crypto/subtle"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// server is the Signaling Service: the WebSocket endpoint plus the static
// front end, both on one origin.
type server struct {
	cfg   config.Config
	rooms *room.Registry
	media *media.Client
	binds *bindGate
	live  *liveness

	// sessionsMu guards sessions: the registered WS delivery targets for
	// seat_update fan-out, keyed by room_id + user_id.
	sessionsMu sync.Mutex
	sessions   map[string]*session
}

func newServer(cfg config.Config) *server {
	return &server{
		cfg:      cfg,
		rooms:    room.NewRegistry(cfg.MaxPeers),
		media:    media.NewClient(cfg.ZLMURL, cfg.Secret),
		binds:    newBindGate(),
		live:     newLiveness(),
		sessions: make(map[string]*session),
	}
}

// roomPasswordOK reports whether an inbound join token satisfies the
// deployment's room password. An unset password accepts every token, which is
// what keeps local runs unchanged.
//
// The comparison is constant time over both inputs' bytes. A plain == would
// leak the length of the matching prefix through timing, and the token is a
// shared secret that an unauthenticated client gets unlimited attempts at.
func (s *server) roomPasswordOK(token string) bool {
	if s.cfg.RoomPassword == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.RoomPassword)) == 1
}

// handler assembles the routes:
//
//   - /ws:          the WebSocket endpoint
//   - /hook/on_*:   the five media-plane hook endpoints
//   - /hook/:       reserved subtree, refuses anything else
//   - /:            the front-end directory
//
// /ws and /hook/* are registered explicitly so they can never be shadowed by,
// or shadow, static files of the same name.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/hook/on_publish", s.handleHookPublish)
	mux.HandleFunc("/hook/on_stream_changed", s.handleHookStreamChanged)
	mux.HandleFunc("/hook/on_sfu_bind", s.handleHookSfuBind)
	mux.HandleFunc("/hook/on_server_started", s.handleHookServerStarted)
	mux.HandleFunc("/hook/on_server_keepalive", s.handleHookServerKeepalive)
	mux.HandleFunc("/hook/", handleHookPlaceholder)
	mux.Handle("/", http.FileServer(http.Dir(s.cfg.WWW)))
	return mux
}

// handleHookPlaceholder keeps the rest of the /hook/ subtree reserved: only
// the five real hook endpoints answer there.
func handleHookPlaceholder(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

var wsUpgrader = websocket.Upgrader{}

func (s *server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade has already answered the HTTP request on failure.
		return
	}
	logger.Infof("ws connected %s", conn.RemoteAddr())
	sess := &session{conn: conn, srv: s, outbox: newOutbox(outboxLimit)}
	go sess.drainOutbox()
	sess.run()
}

// Serve 启动服务并阻塞。它把原先 main.go 里的三步——起存活检测、装 handler、
// 监听——收进库内，让 liveness 与 handler 保持私有。
// Serve starts the service and blocks, keeping liveness and handler private.
func Serve(cfg config.Config) error {
	s := newServer(cfg)
	go s.live.run()
	h := s.handler()
	errCh := make(chan error, 2)
	go func() {
		errCh <- http.ListenAndServe(cfg.Addr, h)
	}()
	if cfg.SSLAddr != "" {
		go func() {
			errCh <- http.ListenAndServeTLS(cfg.SSLAddr, cfg.SSLPem, cfg.SSLPem, h)
		}()
	}
	return <-errCh
}

// NewHandler 返回服务的 http.Handler，供需要在已绑定 listener 上起服务的调用方
// 使用（E2E 测试要拿到真实端口）。它不暴露 server 结构体本身。
// NewHandler exposes the handler without exposing the server struct.
func NewHandler(cfg config.Config) http.Handler {
	return newServer(cfg).handler()
}
