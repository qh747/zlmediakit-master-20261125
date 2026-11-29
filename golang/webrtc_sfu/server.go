package main

import (
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// server is the Signaling Service: the WebSocket endpoint plus the static
// front end, both on one origin.
type server struct {
	cfg   Config
	rooms *RoomRegistry
	media *mediaClient
	binds *bindGate

	// sessionsMu guards sessions: the registered WS delivery targets for
	// seat_update fan-out, keyed by room_id + user_id.
	sessionsMu sync.Mutex
	sessions   map[string]*session
}

func newServer(cfg Config) *server {
	return &server{
		cfg:      cfg,
		rooms:    newRoomRegistry(cfg.MaxPeers),
		media:    newMediaClient(cfg.ZLMURL, cfg.Secret),
		binds:    newBindGate(),
		sessions: make(map[string]*session),
	}
}

// handler assembles the routes:
//
//   - /ws:     the WebSocket endpoint
//   - /hook/*: reserved for the media-plane hook endpoints (ticket 05)
//   - /:       the front-end directory
//
// /ws and /hook/* are registered explicitly so they can never be shadowed by,
// or shadow, static files of the same name.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/hook/", handleHookPlaceholder)
	mux.Handle("/", http.FileServer(http.Dir(s.cfg.WWW)))
	return mux
}

// handleHookPlaceholder keeps the /hook/ subtree reserved. Ticket 05 registers
// the real hook endpoints on more specific patterns under it.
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
	sess := &session{conn: conn, srv: s}
	sess.run()
}
