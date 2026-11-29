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
	if err := http.ListenAndServe(cfg.Addr, newServer(cfg).handler()); err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
}
