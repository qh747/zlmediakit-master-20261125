package config

import (
	"bufio"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration of the Signaling Service. It is loaded
// from one ini file. The only flag is -c.
type Config struct {
	// Path is the ini file that was loaded.
	Path string
	// Addr is the HTTP listen address. It serves the page, /ws, and the hooks.
	Addr string
	// SSLAddr is the HTTPS listen address for the same routes. Empty means
	// HTTPS is off.
	SSLAddr string
	// SSLPem is the PEM holding both the certificate and the private key.
	// Empty when HTTPS is off.
	SSLPem string
	// ZLMURL is the media plane base URL. Its host must be an IP literal or
	// localhost, because a DNS name would never match the media plane's
	// normalized vhost and every Seat would stay unresolved.
	ZLMURL string
	// Secret is the media plane API secret; must be non-empty.
	Secret string
	// MaxPeers is the Seat count of every Room, in [2, 9].
	MaxPeers int
	// WWW is the front-end directory served on the same origin as /ws.
	WWW string
	// ReadTimeout is the WebSocket read deadline. The server never originates
	// pings.
	ReadTimeout time.Duration
	// Log is the file channel beside the executable.
	Log Log
}

// Log is the file-channel retention rule, matching ZLMediaKit's FileChannel.
type Log struct {
	// Level is 0 Trace through 4 Error.
	Level int
	// Dir is the directory slices are written to.
	Dir string
	// MaxDay is how many local days of slices are kept.
	MaxDay int
	// FileMaxCount is the maximum number of slices.
	FileMaxCount int
	// FileMaxSize is the maximum size of one slice, in megabytes.
	FileMaxSize int
}

const (
	defaultConfigName  = "sigConf.ini"
	defaultAddr        = ":8080"
	defaultSSLAddr     = ":8443"
	defaultSSLPem      = "default.pem"
	defaultZLMURL      = ""
	defaultSecret      = ""
	defaultMaxPeers    = 9
	defaultWWW         = ""
	defaultReadTimeout = 75
	defaultLogLevel    = 1
	defaultLogDir      = "log/sfu"
	defaultLogMaxDay   = 7
	defaultLogCount    = 100
	defaultLogSize     = 256
)

// ParseConfig loads the Signaling Service configuration from -c. With no -c,
// the file is sigConf.ini beside the executable. A relative -c is resolved
// against the current working directory. Relative paths inside the file are
// resolved against the executable directory.
func ParseConfig(args []string) (Config, error) {
	return parseConfig(args, executableDir)
}

func executableDir() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("executable path: %w", err)
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("executable path: %w", err)
	}
	return filepath.Dir(p), nil
}

func parseConfig(args []string, exeDir func() (string, error)) (Config, error) {
	fs := flag.NewFlagSet("webrtc_sfu", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("c", "", "configuration file")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if extra := fs.Args(); len(extra) > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", extra[0])
	}

	exe, err := exeDir()
	if err != nil {
		return Config{}, err
	}
	path := *configPath
	if path == "" {
		path = filepath.Join(exe, defaultConfigName)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config file %s: %w", path, err)
	}
	ini, err := parseINI(string(body))
	if err != nil {
		return Config{}, fmt.Errorf("config file %s: %w", path, err)
	}

	cfg := defaults()
	cfg.Path = path
	if err := applyINI(&cfg, ini); err != nil {
		return Config{}, err
	}
	resolvePaths(&cfg, exe)
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func defaults() Config {
	return Config{
		Addr:        defaultAddr,
		SSLAddr:     defaultSSLAddr,
		SSLPem:      defaultSSLPem,
		ZLMURL:      defaultZLMURL,
		Secret:      defaultSecret,
		MaxPeers:    defaultMaxPeers,
		WWW:         defaultWWW,
		ReadTimeout: defaultReadTimeout * time.Second,
		Log: Log{
			Level:        defaultLogLevel,
			Dir:          defaultLogDir,
			MaxDay:       defaultLogMaxDay,
			FileMaxCount: defaultLogCount,
			FileMaxSize:  defaultLogSize,
		},
	}
}

func applyINI(cfg *Config, ini map[string]map[string]string) error {
	httpSec := ini["http"]
	if v, ok := httpSec["addr"]; ok {
		cfg.Addr = v
	}
	if v, ok := httpSec["ssl_addr"]; ok {
		cfg.SSLAddr = v
	}
	if v, ok := httpSec["ssl_pem"]; ok && v != "" {
		cfg.SSLPem = v
	}

	sig := ini["signaling"]
	if v, ok := sig["www"]; ok {
		cfg.WWW = v
	}
	// room_password is ignored. Join passwords belong to each Room and are
	// taken from the creating Member's token. Leftover keys in old files must
	// not fail startup and must not gate joins.
	if v, ok := sig["max_peers"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("max_peers: invalid value %q: %w", v, err)
		}
		cfg.MaxPeers = n
	}
	if v, ok := sig["read_timeout_sec"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("read_timeout_sec: invalid value %q: %w", v, err)
		}
		cfg.ReadTimeout = time.Duration(n) * time.Second
	}

	media := ini["media"]
	if v, ok := media["url"]; ok {
		cfg.ZLMURL = v
	}
	if v, ok := media["secret"]; ok {
		cfg.Secret = v
	}

	logSec := ini["log"]
	if v, ok := logSec["level"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("level: invalid value %q: %w", v, err)
		}
		cfg.Log.Level = n
	}
	if v, ok := logSec["dir"]; ok && v != "" {
		cfg.Log.Dir = v
	}
	if err := applyInt(&cfg.Log.MaxDay, logSec, "max_day"); err != nil {
		return err
	}
	if err := applyInt(&cfg.Log.FileMaxCount, logSec, "file_max_count"); err != nil {
		return err
	}
	if err := applyInt(&cfg.Log.FileMaxSize, logSec, "file_max_size"); err != nil {
		return err
	}
	return nil
}

// applyInt stores an integer from the section. Range checks happen in Validate.
func applyInt(dst *int, sec map[string]string, key string) error {
	v, ok := sec[key]
	if !ok {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("%s: invalid value %q: %w", key, v, err)
	}
	*dst = n
	return nil
}

func resolvePaths(cfg *Config, exe string) {
	cfg.WWW = resolve(exe, cfg.WWW)
	cfg.Log.Dir = resolve(exe, cfg.Log.Dir)
	if cfg.SSLAddr == "" {
		cfg.SSLPem = ""
		return
	}
	if cfg.SSLPem == "" {
		cfg.SSLPem = defaultSSLPem
	}
	cfg.SSLPem = resolve(exe, cfg.SSLPem)
}

func resolve(exe, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(exe, path)
}

// Validate blocks startup on a bad configuration, with a message naming the
// offending value.
func (c Config) Validate() error {
	if c.Addr == "" {
		return fmt.Errorf("addr must not be empty")
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("addr %q: %w", c.Addr, err)
	}
	if c.SSLAddr != "" {
		if _, _, err := net.SplitHostPort(c.SSLAddr); err != nil {
			return fmt.Errorf("ssl_addr %q: %w", c.SSLAddr, err)
		}
		if _, err := tls.LoadX509KeyPair(c.SSLPem, c.SSLPem); err != nil {
			return fmt.Errorf("ssl_pem %q: %w", c.SSLPem, err)
		}
	}
	if c.MaxPeers < 2 || c.MaxPeers > 9 {
		return fmt.Errorf("max_peers must be in [2, 9], got %d", c.MaxPeers)
	}
	if err := validateZLMURL(c.ZLMURL); err != nil {
		return err
	}
	if c.Secret == "" {
		return fmt.Errorf(`api secret must not be empty, got ""`)
	}
	if c.WWW == "" {
		return fmt.Errorf(`www "" is not a directory`)
	}
	info, err := os.Stat(c.WWW)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("www %q is not a directory", c.WWW)
	}
	if c.ReadTimeout < time.Second {
		return fmt.Errorf("read_timeout_sec must be >= 1, got %d", int(c.ReadTimeout/time.Second))
	}
	if c.Log.Level < 0 || c.Log.Level > 4 {
		return fmt.Errorf("level must be in [0, 4], got %d", c.Log.Level)
	}
	if c.Log.MaxDay < 1 {
		return fmt.Errorf("max_day must be >= 1, got %d", c.Log.MaxDay)
	}
	if c.Log.FileMaxCount < 1 {
		return fmt.Errorf("file_max_count must be >= 1, got %d", c.Log.FileMaxCount)
	}
	if c.Log.FileMaxSize < 1 {
		return fmt.Errorf("file_max_size must be >= 1, got %d", c.Log.FileMaxSize)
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

// parseINI 读取 ZLMediaKit 风格的 ini：[section]、key=value、# 或 ; 注释。
// 值是第一个 '=' 之后的整段，行尾 CR 与两侧空白一并去掉：手改配置写下的
// 「max_peers=9 」尾随空格既不让启动失败，也不会混进 secret 这类值里。
// parseINI reads ZLMediaKit-style ini: [section], key=value, # or ; comments.
// The value is everything after the first '=', with the trailing CR and the
// surrounding whitespace stripped: a hand-edited "max_peers=9 " neither fails
// startup nor sneaks its padding into values like the secret.
func parseINI(text string) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string)
	section := ""
	s := bufio.NewScanner(strings.NewReader(text))
	for s.Scan() {
		line := strings.TrimRight(s.Text(), "\r")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			continue
		}
		if strings.HasPrefix(trim, "[") {
			if !strings.HasSuffix(trim, "]") {
				return nil, fmt.Errorf("invalid section %q", trim)
			}
			section = strings.TrimSpace(trim[1 : len(trim)-1])
			if out[section] == nil {
				out[section] = make(map[string]string)
			}
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("invalid line %q", trim)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if section == "" {
			return nil, fmt.Errorf("key %q is outside a section", key)
		}
		if out[section] == nil {
			out[section] = make(map[string]string)
		}
		out[section][key] = val
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
