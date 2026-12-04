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
	/* 启动配置一项一行，键对齐；单行 key=value 在长路径下终端折行更难看。
	   One field per line with aligned keys; a single key=value line wraps worse on long paths. */
	logger.Infof("signaling started")
	logger.Infof("  %-14s = %s", "config", cfg.Path)
	logger.Infof("  %-14s = %s", "http", cfg.Addr)
	logger.Infof("  %-14s = %s", "https", https)
	logger.Infof("  %-14s = %s", "zlm", cfg.ZLMURL)
	logger.Infof("  %-14s = %s", "www", cfg.WWW)
	logger.Infof("  %-14s = %d", "max_peers", cfg.MaxPeers)
	logger.Infof("  %-14s = %s", "room_password", password)
	logger.Infof("  %-14s = %s", "log", cfg.Log.Dir)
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
