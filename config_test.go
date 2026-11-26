package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func configTestFlags() *flag.FlagSet {
	f := flag.NewFlagSet("test", flag.ContinueOnError)
	f.String("config", "dvbbridge.cfg", "")
	f.String("country", "ES", "")
	f.String("listen", ":5004", "")
	f.String("auth", "", "")
	f.String("data", "./data", "")
	f.Bool("ssdp", true, "")
	f.Duration("epg-interval", 4*time.Hour, "")
	return f
}

func TestConfigValuesAndCLIOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.cfg")
	text := `# comment
; another comment
country = GB
listen = :6000
ssdp = false
epg-interval = 30m
auth = "admin:secret # with spaces = yes"
data = "/tmp/a directory"
`
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	f := configTestFlags()
	if err := f.Parse([]string{"-country", "DE", "-ssdp=true", "-config", path}); err != nil {
		t.Fatal(err)
	}
	if err := loadStartupConfig(f); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"country": "DE", "listen": ":6000", "ssdp": "true", "epg-interval": "30m0s", "auth": "admin:secret # with spaces = yes", "data": "/tmp/a directory"} {
		if got := f.Lookup(key).Value.String(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestConfigMissingAndDisabled(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.cfg")
	f := configTestFlags()
	f.Lookup("config").Value.Set(missing)
	if err := loadStartupConfig(f); err != nil {
		t.Fatal("implicit missing config must be optional", err)
	}
	if f.Lookup("country").Value.String() != "ES" {
		t.Fatal("ES default changed")
	}
	f = configTestFlags()
	f.Parse([]string{"-config", missing})
	if err := loadStartupConfig(f); err == nil {
		t.Fatal("explicit missing config accepted")
	}
	f = configTestFlags()
	f.Parse([]string{"-config="})
	if err := loadStartupConfig(f); err != nil {
		t.Fatal("config disable failed", err)
	}
}

func TestConfigErrors(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"country GB", "expected key = value"},
		{"typo = secret", "unknown setting"},
		{"country = ES\ncountry = GB", "duplicate setting"},
		{"ssdp = secret-value", "invalid value for ssdp"},
		{"epg-interval = secret-value", "invalid value for epg-interval"},
		{`auth = "secret-value`, "invalid quoted value"},
		{"config = nested.cfg", "config cannot be set"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "invalid.cfg")
			if err := os.WriteFile(path, []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			f := configTestFlags()
			f.Parse([]string{"-config", path})
			err := loadStartupConfig(f)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), path+":") {
				t.Fatalf("error = %v", err)
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Fatal("config value leaked into error")
			}
		})
	}
}

func TestRootDirectoryPaths(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "dvbbridge.cfg")
	text := "root-dir = runtime\ndata = state\nmuxes = plans/muxes.json\nauth-file = secrets/auth\ntls-cert = tls/cert.pem\ntls-key = \n"
	if err := os.WriteFile(configPath, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	f := configTestFlags()
	f.String("root-dir", ".", "")
	for _, name := range []string{"muxes", "auth-file", "tls-cert", "tls-key"} {
		f.String(name, "", "")
	}
	absoluteCert := filepath.Join(root, "absolute-cert.pem")
	if err := f.Parse([]string{"-root-dir", root, "-data", "override", "-tls-cert", absoluteCert}); err != nil {
		t.Fatal(err)
	}
	if err := loadStartupConfig(f); err != nil {
		t.Fatal("config was not found under CLI root", err)
	}
	if err := resolveStartupPaths(f); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"root-dir": root, "data": filepath.Join(root, "override"), "muxes": filepath.Join(root, "plans/muxes.json"), "auth-file": filepath.Join(root, "secrets/auth"), "tls-cert": absoluteCert, "tls-key": ""} {
		if got := f.Lookup(key).Value.String(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// Without a CLI root, the root from the file applies after the file is read.
	f = configTestFlags()
	f.String("root-dir", ".", "")
	if err := f.Parse([]string{"-config", configPath}); err != nil {
		t.Fatal(err)
	}
	// Register optional file parameters before loading.
	for _, name := range []string{"muxes", "auth-file", "tls-cert", "tls-key"} {
		f.String(name, "", "")
	}
	if err := loadStartupConfig(f); err != nil {
		t.Fatal(err)
	}
	if err := resolveStartupPaths(f); err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.Abs("runtime")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Lookup("data").Value.String(); got != filepath.Join(wantRoot, "state") {
		t.Fatal("file root ignored", got)
	}
}

func TestDefaultRootPreservesOptionalPaths(t *testing.T) {
	f := configTestFlags()
	f.String("root-dir", ".", "")
	f.String("auth-file", "", "")
	if err := resolveStartupPaths(f); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("./data")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Lookup("data").Value.String(); got != want {
		t.Fatal("default data changed", got)
	}
	if got := f.Lookup("auth-file").Value.String(); got != "" {
		t.Fatal("empty optional path became enabled", got)
	}
}
