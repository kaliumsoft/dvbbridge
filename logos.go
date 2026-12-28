package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

var logoName = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (a *App) logoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /logos/{hash}", func(w http.ResponseWriter, r *http.Request) {
		hash := r.PathValue("hash")
		if !logoName.MatchString(hash) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
		file, err := os.Open(filepath.Join(a.dataDir, "logos", hash))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			http.Error(w, "Cannot read logo", 500)
			return
		}
		head := make([]byte, 512)
		n, _ := file.Read(head)
		mediaType := http.DetectContentType(head[:n])
		// Only validated raster images and picons SVGs enter this directory.
		switch mediaType {
		case "image/png", "image/jpeg", "image/gif":
		default:
			mediaType = "image/svg+xml"
		}
		w.Header().Set("Content-Type", mediaType)
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			http.Error(w, "Cannot read logo", 500)
			return
		}
		http.ServeContent(w, r, hash, info.ModTime(), file)
	})
	mux.HandleFunc("PUT /api/channels/{id}/logo", a.updateLogo)
	mux.HandleFunc("POST /api/logos/discover", a.discoverLogos)
	mux.HandleFunc("DELETE /api/channels/{id}/logo", a.updateLogo)
}

func (a *App) updateLogo(w http.ResponseWriter, r *http.Request) {
	logo := ""
	var data []byte
	if r.Method == http.MethodPut {
		// A non-form media type prevents cross-origin browser form submissions.
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "image/png" && mt != "image/jpeg" && mt != "image/gif" {
			http.Error(w, "Use a PNG, JPEG or GIF image", 415)
			return
		}
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
		if err != nil {
			http.Error(w, "Logo must be at most 512 KiB", 413)
			return
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || "image/"+format != mt || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4096 || cfg.Height > 4096 {
			http.Error(w, "Invalid image or dimensions exceed 4096 pixels", 400)
			return
		}
		if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
			http.Error(w, "Invalid image", 400)
			return
		}
	} else if !requireJSON(w, r) {
		return
	}
	a.mu.Lock()
	unlock := sync.OnceFunc(a.mu.Unlock)
	defer unlock()
	for i := range a.state.Channels {
		c := &a.state.Channels[i]
		if c.ID != r.PathValue("id") {
			continue
		}
		if data != nil {
			var err error
			logo, err = a.storeLogo(data)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
		}
		previous, previousSource := c.Logo, c.LogoSource
		c.Logo = logo
		c.LogoSource = ""
		if err := a.saveStateLocked(); err != nil {
			c.Logo = previous
			c.LogoSource = previousSource
			http.Error(w, err.Error(), 500)
			return
		}
		saved := *c
		unlock()
		writeJSON(w, 200, saved)
		return
	}
	http.NotFound(w, r)
}

// storeLogo writes immutable, content-addressed images. The caller validates data.
func (a *App) storeLogo(data []byte) (string, error) {
	logo := fmt.Sprintf("/logos/%x", sha256.Sum256(data))
	dir := filepath.Join(a.dataDir, "logos")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "upload-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, filepath.Base(logo)))
	}
	return logo, err
}
