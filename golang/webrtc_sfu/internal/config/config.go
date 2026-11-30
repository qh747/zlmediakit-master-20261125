package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration of the Signaling Service. Every flag has
// a same-named environment variable override (e.g. -max_peers / max_peers),
// and the environment variable wins over the flag, so the same binary works
// for local runs and containers without a config file.
type Config struct {
	// Addr is the HTTP listen address hosting the WebSocket endpoint and the
	// static front end.
	Addr string
	// ZLMURL is the media plane base URL. Startup validation requires its
	// host to be an IP literal or localhost, because a DNS name would never
	// match the media plane's normalized vhost and every Seat would stay
	// unresolved.
	ZLMURL string
	// Secret is the media plane API secret; must be non-empty.
	Secret string
	// MaxPeers is the Seat count of every Room, in [2, 9].
	MaxPeers int
	// RoomPassword gates joining: a Member whose join carries a different
	// token is refused before a Seat is allocated. Empty means the deployment
	// does not check, which keeps local runs unchanged.
	RoomPassword string
	// WWW is the front-end directory served on the same origin as /ws.
	WWW string
	// ReadTimeout is the WebSocket read deadline: a client that stops sending
	// ping frames is dropped after this long. The server never originates
	// pings.
	ReadTimeout time.Duration
}

// Default values for the flags.
const (
	defaultAddr         = ":8080"
	defaultZLMURL       = "http://127.0.0.1:80"
	defaultSecret       = ""
	defaultMaxPeers     = 9
	defaultRoomPassword = ""
	defaultWWW          = "www/webrtc_sfu"
	defaultReadTimeout  = 75 * time.Second

	// minRoomPasswordLen is the shortest accepted room password. The check
	// exists to catch a configuration that looks like protection without
	// being one; it is not a strength policy.
	minRoomPasswordLen = 4
)

// ParseConfig builds a Config from command-line style args and environment
// lookups, then validates it. args excludes the program name. lookupEnv is
// typically os.LookupEnv; same-named environment variables override the flags.
func ParseConfig(args []string, lookupEnv func(string) (string, bool)) (Config, error) {
	cfg := Config{
		Addr:         defaultAddr,
		ZLMURL:       defaultZLMURL,
		Secret:       defaultSecret,
		MaxPeers:     defaultMaxPeers,
		RoomPassword: defaultRoomPassword,
		WWW:          defaultWWW,
		ReadTimeout:  defaultReadTimeout,
	}

	fs := flag.NewFlagSet("webrtc_sfu", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "HTTP listen address")
	fs.StringVar(&cfg.ZLMURL, "zlm", cfg.ZLMURL, "media plane base URL")
	fs.StringVar(&cfg.Secret, "secret", cfg.Secret, "media plane API secret")
	fs.IntVar(&cfg.MaxPeers, "max_peers", cfg.MaxPeers, "Seat count per Room, in [2, 9]")
	fs.StringVar(&cfg.RoomPassword, "room_password", cfg.RoomPassword, "Room join password; empty disables the check")
	fs.StringVar(&cfg.WWW, "www", cfg.WWW, "front-end directory served on the WS origin")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	if lookupEnv != nil {
		if v, ok := lookupEnv("addr"); ok {
			cfg.Addr = v
		}
		if v, ok := lookupEnv("zlm"); ok {
			cfg.ZLMURL = v
		}
		if v, ok := lookupEnv("secret"); ok {
			cfg.Secret = v
		}
		if v, ok := lookupEnv("www"); ok {
			cfg.WWW = v
		}
		if v, ok := lookupEnv("max_peers"); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return Config{}, fmt.Errorf("max_peers: invalid value %q in environment: %w", v, err)
			}
			cfg.MaxPeers = n
		}
		if v, ok := lookupEnv("room_password"); ok {
			cfg.RoomPassword = v
		}
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate blocks startup on a bad configuration, with a message naming the
// offending value.
func (c Config) Validate() error {
	if c.MaxPeers < 2 || c.MaxPeers > 9 {
		return fmt.Errorf("max_peers must be in [2, 9], got %d", c.MaxPeers)
	}
	if err := validateZLMURL(c.ZLMURL); err != nil {
		return err
	}
	if c.Secret == "" {
		return fmt.Errorf(`api secret must not be empty, got ""`)
	}
	// A short password is not a weak password warning: it is a configuration
	// that looks like protection but is guessable, so startup is the place to
	// stop it. Empty stays legal because it means "no check".
	if c.RoomPassword != "" && len(c.RoomPassword) < minRoomPasswordLen {
		return fmt.Errorf("room_password must be at least %d characters when set, got %d",
			minRoomPasswordLen, len(c.RoomPassword))
	}
	return nil
}

func validateZLMURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("media-plane URL %q is not parseable: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("media-plane URL %q must be an absolute http(s) URL", raw)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("media-plane URL %q has no host", raw)
	}
	if net.ParseIP(host) == nil && !strings.EqualFold(host, "localhost") {
		return fmt.Errorf("media-plane URL %q: host %q must be an IP literal or localhost", raw, host)
	}
	return nil
}
