package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	cfg, err := ParseConfig(os.Args[1:], os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
	s := newServer(cfg)
	// The liveness checker turns missed on_server_keepalive reports into the
	// unavailable state; hook handlers stay non-blocking.
	go s.live.run()
	if err := http.ListenAndServe(cfg.Addr, s.handler()); err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
}
