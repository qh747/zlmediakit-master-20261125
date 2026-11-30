package config

import (
	"strings"
	"testing"
	"time"
)

// envFrom builds a lookupEnv function from a map.
func envFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := ParseConfig(nil, envFrom(map[string]string{"secret": "s3cret"}))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Addr != ":8080" {
		t.Errorf("Addr = %q, want %q", cfg.Addr, ":8080")
	}
	if cfg.ZLMURL != "http://127.0.0.1:80" {
		t.Errorf("ZLMURL = %q, want %q", cfg.ZLMURL, "http://127.0.0.1:80")
	}
	if cfg.MaxPeers != 9 {
		t.Errorf("MaxPeers = %d, want 9", cfg.MaxPeers)
	}
	if cfg.WWW != "www/webrtc_sfu" {
		t.Errorf("WWW = %q, want %q", cfg.WWW, "www/webrtc_sfu")
	}
	if cfg.ReadTimeout != 75*time.Second {
		t.Errorf("ReadTimeout = %v, want 75s", cfg.ReadTimeout)
	}
}

func TestParseConfigFlags(t *testing.T) {
	args := []string{
		"-addr", ":9090",
		"-zlm", "http://10.0.0.2:8081",
		"-secret", "flagsecret",
		"-max_peers", "3",
		"-www", "/srv/panel",
	}
	cfg, err := ParseConfig(args, envFrom(nil))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Addr != ":9090" || cfg.ZLMURL != "http://10.0.0.2:8081" || cfg.Secret != "flagsecret" ||
		cfg.MaxPeers != 3 || cfg.WWW != "/srv/panel" {
		t.Errorf("flags not applied: %+v", cfg)
	}
}

func TestParseConfigEnvOverrides(t *testing.T) {
	// Same-named environment variables override the flags.
	args := []string{"-secret", "flagsecret", "-max_peers", "3", "-zlm", "http://10.0.0.2:8081"}
	env := map[string]string{
		"secret":    "envsecret",
		"max_peers": "6",
		"zlm":       "http://192.168.0.1:8082",
	}
	cfg, err := ParseConfig(args, envFrom(env))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Secret != "envsecret" {
		t.Errorf("Secret = %q, want %q (env must override flag)", cfg.Secret, "envsecret")
	}
	if cfg.MaxPeers != 6 {
		t.Errorf("MaxPeers = %d, want 6 (env must override flag)", cfg.MaxPeers)
	}
	if cfg.ZLMURL != "http://192.168.0.1:8082" {
		t.Errorf("ZLMURL = %q, want %q (env must override flag)", cfg.ZLMURL, "http://192.168.0.1:8082")
	}
}

func TestParseConfigValidation(t *testing.T) {
	type tc struct {
		name         string
		args         []string
		env          map[string]string
		wantContains []string
	}
	cases := []tc{
		{
			name:         "max_peers below range",
			args:         []string{"-secret", "s", "-max_peers", "1"},
			wantContains: []string{"max_peers", "1"},
		},
		{
			name:         "max_peers above range",
			args:         []string{"-secret", "s", "-max_peers", "13"},
			wantContains: []string{"max_peers", "13"},
		},
		{
			name:         "max_peers zero",
			args:         []string{"-secret", "s", "-max_peers", "0"},
			wantContains: []string{"max_peers", "0"},
		},
		{
			name:         "max_peers negative",
			args:         []string{"-secret", "s", "-max_peers", "-3"},
			wantContains: []string{"max_peers", "-3"},
		},
		{
			name:         "max_peers from env out of range names the value",
			env:          map[string]string{"secret": "s", "max_peers": "27"},
			wantContains: []string{"max_peers", "27"},
		},
		{
			name:         "max_peers invalid env value",
			env:          map[string]string{"secret": "s", "max_peers": "many"},
			wantContains: []string{"max_peers", "many"},
		},
		{
			name:         "unparseable media-plane URL",
			args:         []string{"-secret", "s", "-zlm", "http://exa mple.com:80"},
			wantContains: []string{"http://exa mple.com:80"},
		},
		{
			name:         "media-plane URL host is a DNS name",
			args:         []string{"-secret", "s", "-zlm", "http://media.example.com:8080"},
			wantContains: []string{"http://media.example.com:8080", "media.example.com"},
		},
		{
			name:         "media-plane URL host is a DNS name without port",
			args:         []string{"-secret", "s", "-zlm", "http://localhost.localdomain"},
			wantContains: []string{"localhost.localdomain"},
		},
		{
			name:         "empty api secret names the value",
			args:         []string{"-secret", ""},
			wantContains: []string{"secret", `""`},
		},
		{
			name:         "missing api secret",
			args:         nil,
			wantContains: []string{"secret"},
		},
		{
			name:         "room password shorter than the minimum",
			args:         []string{"-secret", "s", "-room_password", "abc"},
			wantContains: []string{"room_password", "4", "3"},
		},
		{
			name:         "single-character room password from env",
			env:          map[string]string{"secret": "s", "room_password": "x"},
			wantContains: []string{"room_password"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseConfig(c.args, envFrom(c.env))
			if err == nil {
				t.Fatal("ParseConfig accepted invalid config, want startup blocked")
			}
			for _, want := range c.wantContains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name offending value %q", err.Error(), want)
				}
			}
		})
	}
}

// TestParseConfigRoomPassword pins the password's flag/env plumbing and the
// boundary at the minimum length. Empty must stay legal: it is how a
// deployment opts out of the check.
func TestParseConfigRoomPassword(t *testing.T) {
	t.Run("absent means no check", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"-secret", "s"}, envFrom(nil))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.RoomPassword != "" {
			t.Errorf("RoomPassword = %q, want empty so the check is off", cfg.RoomPassword)
		}
	})
	t.Run("flag", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"-secret", "s", "-room_password", "abcd"}, envFrom(nil))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.RoomPassword != "abcd" {
			t.Errorf("RoomPassword = %q, want %q", cfg.RoomPassword, "abcd")
		}
	})
	t.Run("env overrides flag", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"-secret", "s", "-room_password", "fromflag"},
			envFrom(map[string]string{"room_password": "fromenv"}))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.RoomPassword != "fromenv" {
			t.Errorf("RoomPassword = %q, want %q (env must override flag)", cfg.RoomPassword, "fromenv")
		}
	})
	t.Run("minimum length is inclusive", func(t *testing.T) {
		if _, err := ParseConfig([]string{"-secret", "s", "-room_password", "abcd"}, envFrom(nil)); err != nil {
			t.Errorf("a 4-character password was rejected: %v", err)
		}
	})
}

func TestParseConfigAcceptsValidHosts(t *testing.T) {
	for _, host := range []string{
		"http://127.0.0.1:80",
		"http://10.0.0.2:8081",
		"http://[::1]:8080",
		"https://192.168.1.10",
		"http://localhost:8080",
		"http://localhost",
	} {
		t.Run(host, func(t *testing.T) {
			cfg, err := ParseConfig([]string{"-secret", "s", "-zlm", host}, envFrom(nil))
			if err != nil {
				t.Fatalf("ParseConfig(%q): %v", host, err)
			}
			if cfg.ZLMURL != host {
				t.Errorf("ZLMURL = %q, want %q", cfg.ZLMURL, host)
			}
		})
	}
}
