package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// loadStartupConfig applies key=value settings only to flags not explicitly set
// on the command line. A missing implicit dvbbridge.cfg is optional; an explicit
// -config path must exist. An empty -config disables file loading.
func loadStartupConfig(flags *flag.FlagSet) error {
	configFlag := flags.Lookup("config")
	if configFlag == nil {
		return errors.New("config flag is not registered")
	}
	path := configFlag.Value.String()
	if path == "" {
		return nil
	}
	// The CLI root is known before the file is opened. A root-dir inside the
	// file applies to runtime paths; it cannot relocate the file already opened.
	if root := flags.Lookup("root-dir"); root != nil && !filepath.IsAbs(path) {
		path = filepath.Join(root.Value.String(), path)
	}
	explicit := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !explicit["config"] {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	seen := map[string]bool{}
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") || strings.HasPrefix(text, ";") {
			continue
		}
		key, value, ok := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		fail := func(message string) error { return fmt.Errorf("config %s:%d: %s", path, line, message) }
		if !ok || key == "" {
			return fail("expected key = value")
		}
		if key == "config" {
			return fail("config cannot be set inside a config file")
		}
		f := flags.Lookup(key)
		if f == nil {
			return fail("unknown setting " + strconv.Quote(key))
		}
		if seen[key] {
			return fail("duplicate setting " + strconv.Quote(key))
		}
		seen[key] = true
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return fail("invalid quoted value for " + key)
			}
			value = unquoted
		}
		if explicit[key] {
			continue
		}
		if err := f.Value.Set(value); err != nil {
			// Do not include values or parser errors: config files may contain secrets.
			return fail("invalid value for " + key)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("config %s:%d: cannot read setting: %w", path, line+1, err)
	}
	return nil
}

// resolveStartupPaths runs after config loading so CLI overrides and config
// values share the same root. It never changes the process working directory.
func resolveStartupPaths(flags *flag.FlagSet) error {
	rootFlag := flags.Lookup("root-dir")
	if rootFlag == nil {
		return errors.New("root-dir flag is not registered")
	}
	root, err := filepath.Abs(rootFlag.Value.String())
	if err != nil {
		return fmt.Errorf("root-dir: %w", err)
	}
	if err := rootFlag.Value.Set(root); err != nil {
		return err
	}
	for _, name := range []string{"data", "muxes", "auth-file", "tls-cert", "tls-key"} {
		f := flags.Lookup(name)
		if f == nil {
			continue
		}
		path := f.Value.String()
		if path == "" || filepath.IsAbs(path) {
			continue
		}
		if err := f.Value.Set(filepath.Join(root, path)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
