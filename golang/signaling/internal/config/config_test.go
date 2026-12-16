package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func exeAt(dir string) func() (string, error) {
	return func() (string, error) { return dir, nil }
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeCert(t *testing.T, path string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "signaling"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	pem.Encode(&buf, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	writeFile(t, path, buf.String())
}

// baseINI 是一份合法配置。www 与 pem 写绝对路径，测试不依赖可执行文件住在
// 哪里。HTTPS 默认关闭，要用时由具体用例打开。
// baseINI is a legal file. www and pem are absolute so the test does not
// depend on where the executable lives. HTTPS is off unless a case turns it on.
func baseINI(www, secret string) string {
	return "" +
		"[http]\n" +
		"addr=:9090\n" +
		"ssl_addr=\n" +
		"ssl_pem=default.pem\n" +
		"\n" +
		"[signaling]\n" +
		"www=" + www + "\n" +
		"max_peers=3\n" +
		"room_password=\n" +
		"read_timeout_sec=40\n" +
		"\n" +
		"[media]\n" +
		"url=http://127.0.0.1:80\n" +
		"secret=" + secret + "\n" +
		"\n" +
		"[log]\n" +
		"level=2\n" +
		"dir=log/signaling\n" +
		"max_day=7\n" +
		"file_max_count=100\n" +
		"file_max_size=256\n"
}

func load(t *testing.T, exe, body string, args []string) (Config, error) {
	t.Helper()
	path := filepath.Join(exe, "given.ini")
	writeFile(t, path, body)
	if args == nil {
		args = []string{"-c", path}
	}
	return parseConfig(args, exeAt(exe))
}

func TestParseConfigFile(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	writeFile(t, filepath.Join(www, "index.html"), "")
	cfg, err := load(t, exe, baseINI(www, "s3cret"), nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.Addr != ":9090" || cfg.SSLAddr != "" || cfg.MaxPeers != 3 || cfg.Secret != "s3cret" {
		t.Errorf("file values not applied: %+v", cfg)
	}
	if cfg.ReadTimeout != 40*time.Second {
		t.Errorf("ReadTimeout = %v, want 40s", cfg.ReadTimeout)
	}
	if cfg.Log.Level != 2 {
		t.Errorf("log level = %d, want 2", cfg.Log.Level)
	}
	if cfg.WWW != www {
		t.Errorf("WWW = %q, want %q", cfg.WWW, www)
	}
	// 相对的日志目录按可执行文件所在目录解析。
	// A relative log dir is resolved against the executable directory.
	if cfg.Log.Dir != filepath.Join(exe, "log", "signaling") {
		t.Errorf("log dir = %q, want it under the executable directory", cfg.Log.Dir)
	}
	if cfg.SSLPem != "" {
		t.Errorf("SSLPem = %q, want empty when HTTPS is off", cfg.SSLPem)
	}
}

func TestParseConfigDefaults(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCert(t, filepath.Join(exe, "default.pem"))
	body := "[signaling]\nwww=" + www + "\n[media]\nurl=http://127.0.0.1:80\nsecret=s3cret\n"
	cfg, err := load(t, exe, body, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.Addr != ":8080" || cfg.SSLAddr != ":8443" || cfg.MaxPeers != 9 || cfg.ReadTimeout != 75*time.Second {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if cfg.Log.Level != 1 || cfg.Log.MaxDay != 7 || cfg.Log.FileMaxCount != 100 || cfg.Log.FileMaxSize != 256 {
		t.Errorf("log defaults not applied: %+v", cfg.Log)
	}
	if cfg.Log.Dir != filepath.Join(exe, "log", "signaling") {
		t.Errorf("log dir = %q", cfg.Log.Dir)
	}
	if cfg.SSLPem != filepath.Join(exe, "default.pem") {
		t.Errorf("SSLPem = %q", cfg.SSLPem)
	}
}

func TestParseConfigDefaultPath(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "site")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(exe, defaultConfigName), baseINI(www, "from-default"))
	cfg, err := parseConfig(nil, exeAt(exe))
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.Secret != "from-default" {
		t.Errorf("Secret = %q, want the file beside the executable", cfg.Secret)
	}
	if cfg.Path != filepath.Join(exe, defaultConfigName) {
		t.Errorf("Path = %q", cfg.Path)
	}
}

func TestParseConfigKeepsEqualsInSecret(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(baseINI(www, "a=b=c"), "\n", "\r\n", -1)
	cfg, err := load(t, exe, body, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.Secret != "a=b=c" {
		t.Errorf("Secret = %q, want the bytes after the first '='", cfg.Secret)
	}
}

func TestParseConfigRelativeToExecutable(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCert(t, filepath.Join(exe, "default.pem"))
	body := strings.Replace(baseINI("www", "s"), "ssl_addr=\n", "ssl_addr=:8443\n", 1)
	cfg, err := load(t, exe, body, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.WWW != www {
		t.Errorf("WWW = %q, want %q", cfg.WWW, www)
	}
	if cfg.SSLPem != filepath.Join(exe, "default.pem") {
		t.Errorf("SSLPem = %q, want it beside the executable", cfg.SSLPem)
	}
	if cfg.SSLAddr != ":8443" {
		t.Errorf("SSLAddr = %q", cfg.SSLAddr)
	}
}

func TestParseConfigRejects(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
		args []string
		want []string
	}{
		{
			name: "missing file",
			args: []string{"-c", filepath.Join(exe, "nope.ini")},
			want: []string{"nope.ini"},
		},
		{
			name: "removed flag",
			args: []string{"-addr", ":1"},
			want: []string{"-addr"},
		},
		{
			name: "max_peers below range",
			body: strings.Replace(baseINI(www, "s"), "max_peers=3", "max_peers=1", 1),
			want: []string{"max_peers", "1"},
		},
		{
			name: "max_peers above range",
			body: strings.Replace(baseINI(www, "s"), "max_peers=3", "max_peers=13", 1),
			want: []string{"max_peers", "13"},
		},
		{
			name: "max_peers not a number",
			body: strings.Replace(baseINI(www, "s"), "max_peers=3", "max_peers=many", 1),
			want: []string{"max_peers", "many"},
		},
		{
			name: "empty secret",
			body: baseINI(www, ""),
			want: []string{"secret", `""`},
		},
		{
			name: "media host is a DNS name",
			body: strings.Replace(baseINI(www, "s"), "http://127.0.0.1:80", "http://media.example.com:8080", 1),
			want: []string{"media.example.com"},
		},
		{
			name: "www is not a directory",
			body: baseINI(filepath.Join(exe, "missing"), "s"),
			want: []string{"www"},
		},
		{
			name: "read timeout zero",
			body: strings.Replace(baseINI(www, "s"), "read_timeout_sec=40", "read_timeout_sec=0", 1),
			want: []string{"read_timeout_sec", "0"},
		},
		{
			name: "log level out of range",
			body: strings.Replace(baseINI(www, "s"), "level=2", "level=5", 1),
			want: []string{"level", "5"},
		},
		{
			name: "log slice size zero",
			body: strings.Replace(baseINI(www, "s"), "file_max_size=256", "file_max_size=0", 1),
			want: []string{"file_max_size", "0"},
		},
		{
			name: "https without a certificate",
			body: strings.Replace(baseINI(www, "s"), "ssl_addr=\n", "ssl_addr=:8443\n", 1),
			want: []string{"default.pem"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := load(t, exe, c.body, c.args)
			if err == nil {
				t.Fatal("parseConfig accepted invalid config")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err.Error(), want)
				}
			}
		})
	}
}

// TestParseConfigIgnoresLegacyRoomPassword：room_password 过去用来拦入会、拒
// 短于 4 的值。它现在不再被读取，遗留的短值或带标点的值都不得让启动失败。
// TestParseConfigIgnoresLegacyRoomPassword: room_password used to gate joins
// and reject values shorter than 4. It is no longer read, so a short or
// punctuated leftover must not fail startup.
func TestParseConfigIgnoresLegacyRoomPassword(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, pw := range []string{"abc", "abcd", "not-the-room-token"} {
		t.Run(pw, func(t *testing.T) {
			body := strings.Replace(baseINI(www, "s"), "room_password=", "room_password="+pw, 1)
			if _, err := load(t, exe, body, nil); err != nil {
				t.Fatalf("parseConfig(room_password=%s): %v", pw, err)
			}
		})
	}
}

// TestParseConfigTrimsValueWhitespace：手改 ini 常见的形状是值带尾随空格或
// 两侧空白。「max_peers=9 」要能照常解析成 9，secret 两侧的空白也不能混进
// 配置里去。
// TestParseConfigTrimsValueWhitespace: the shape a hand-edited ini commonly
// carries is a value with trailing or surrounding whitespace. A
// "max_peers=9 " must still parse as 9, and spaces around the secret must
// not end up in it.
func TestParseConfigTrimsValueWhitespace(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	body := baseINI(www, "s3cret")
	body = strings.Replace(body, "max_peers=3\n", "max_peers=3 \n", 1)
	body = strings.Replace(body, "secret=s3cret\n", "secret= s3cret \n", 1)
	cfg, err := load(t, exe, body, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.MaxPeers != 3 {
		t.Errorf("MaxPeers = %d, want 3 with the trailing space ignored", cfg.MaxPeers)
	}
	if cfg.Secret != "s3cret" {
		t.Errorf("Secret = %q, want the surrounding spaces stripped", cfg.Secret)
	}
}

// TestParseConfigHookSecret：缺节、空白都是未配置，启动照常；写了的值去掉
// 两侧空白，并且不碰到媒体面的 api secret。
// TestParseConfigHookSecret: a missing section or a blank value is unset and
// startup still succeeds. A written value has its surrounding space removed,
// and the media-plane api secret is left alone.
func TestParseConfigHookSecret(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := load(t, exe, baseINI(www, "s3cret"), nil)
	if err != nil {
		t.Fatalf("parseConfig without [hook]: %v", err)
	}
	if cfg.HookSecret != "" {
		t.Errorf("HookSecret = %q, want empty when the section is missing", cfg.HookSecret)
	}
	if cfg.Secret != "s3cret" {
		t.Errorf("Secret = %q, want the api secret untouched", cfg.Secret)
	}

	blank := baseINI(www, "s3cret") + "\n[hook]\nsecret=\n"
	cfg, err = load(t, exe, blank, nil)
	if err != nil {
		t.Fatalf("parseConfig with a blank hook secret: %v", err)
	}
	if cfg.HookSecret != "" {
		t.Errorf("HookSecret = %q, want empty when the value is blank", cfg.HookSecret)
	}

	spaced := baseINI(www, "s3cret") + "\n[hook]\nsecret= hook-s3cret \n"
	cfg, err = load(t, exe, spaced, nil)
	if err != nil {
		t.Fatalf("parseConfig with a padded hook secret: %v", err)
	}
	if cfg.HookSecret != "hook-s3cret" {
		t.Errorf("HookSecret = %q, want the surrounding spaces stripped", cfg.HookSecret)
	}
	if cfg.Secret != "s3cret" {
		t.Errorf("Secret = %q, want the api secret untouched", cfg.Secret)
	}
}

func TestParseConfigAcceptsValidHosts(t *testing.T) {
	exe := t.TempDir()
	www := filepath.Join(exe, "www")
	if err := os.Mkdir(www, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{
		"http://127.0.0.1:80",
		"http://10.0.0.2:8081",
		"http://[::1]:8080",
		"https://192.168.1.10",
		"http://localhost:8080",
		"http://localhost",
	} {
		t.Run(host, func(t *testing.T) {
			body := strings.Replace(baseINI(www, "s"), "http://127.0.0.1:80", host, 1)
			cfg, err := load(t, exe, body, nil)
			if err != nil {
				t.Fatalf("parseConfig(%q): %v", host, err)
			}
			if cfg.ZLMURL != host {
				t.Errorf("ZLMURL = %q, want %q", cfg.ZLMURL, host)
			}
		})
	}
}
