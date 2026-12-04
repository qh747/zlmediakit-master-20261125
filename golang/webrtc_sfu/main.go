package main

import (
	"fmt"
	"os"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/sfu"
)

func main() {
	cfg, err := config.ParseConfig(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
	if err := logger.Init(logger.Options{
		Level:         logger.Level(cfg.Log.Level),
		Dir:           cfg.Log.Dir,
		MaxDay:        cfg.Log.MaxDay,
		FileMaxCount:  cfg.Log.FileMaxCount,
		FileMaxSizeMB: cfg.Log.FileMaxSize,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "webrtc_sfu:", err)
		os.Exit(1)
	}
	https := cfg.SSLAddr
	if https == "" {
		https = "off"
	}
	password := "off"
	if cfg.RoomPassword != "" {
		password = "set"
	}
	logger.Infof("start config=%s http=%s https=%s zlm=%s www=%s max_peers=%d room_password=%s log=%s",
		cfg.Path, cfg.Addr, https, cfg.ZLMURL, cfg.WWW, cfg.MaxPeers, password, cfg.Log.Dir)
	err = sfu.Serve(cfg)
	if err != nil {
		logger.Errorf("serve: %v", err)
	}
	// os.Exit skips defers, so the file channel is closed on the way out.
	// A second signal calls os.Exit itself and does not reach this line.
	logger.Close()
	if err != nil {
		os.Exit(1)
	}
}
