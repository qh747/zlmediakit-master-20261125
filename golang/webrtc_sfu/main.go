package main

import (
	"fmt"
	"os"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/sfu"
)

func main() {
	cfg, err := config.ParseConfig(os.Args[1:], os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
	if err := sfu.Serve(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
}
