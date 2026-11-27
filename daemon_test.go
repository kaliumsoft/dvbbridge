package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartDaemon(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	for i := 0; i < 2; i++ {
		cmd, err := startDaemon("/bin/sh", []string{"-c", "printf out; printf err >&2; test ! -t 0"}, dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "dvbbridge.log")
	output, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "out") != 2 || strings.Count(string(output), "err") != 2 {
		t.Fatalf("output: %q", output)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("log permissions: %v", info.Mode())
	}
	if _, err := startDaemon("/nonexistent/dvbbridge", nil, dir); err == nil {
		t.Fatal("missing executable accepted")
	}
}
