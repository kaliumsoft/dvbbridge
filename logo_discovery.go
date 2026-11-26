package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	iptvChannelsURL = "https://iptv-org.github.io/api/channels.json"
	iptvLogosURL    = "https://iptv-org.github.io/api/logos.json"
	piconsIndexURL  = "https://raw.githubusercontent.com/picons/picons/master/build-source/snp.index"
	piconsTreeURL   = "https://api.github.com/repos/picons/picons/git/trees/master?recursive=1"
	piconsImageBase = "https://raw.githubusercontent.com/picons/picons/master/"
)

type catalogueChannel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	AltNames []string `json:"alt_names"`
	Country  string   `json:"country"`
	Closed   *string  `json:"closed"`
}
type catalogueLogo struct {
	Channel string `json:"channel"`
	Feed    string `json:"feed"`
	InUse   bool   `json:"in_use"`
	Format  string `json:"format"`
	URL     string `json:"url"`
}
type logoDiscoveryResult struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Source string `json:"source,omitempty"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Downloads never connect to LAN/loopback addresses, including after redirects.
// The catalogues are fixed, but their image links are maintained externally.
func logoHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if !ip.IP.IsGlobalUnicast() || ip.IP.IsPrivate() || ip.IP.IsLoopback() || ip.IP.IsLinkLocalUnicast() {
				return nil, errors.New("logo host resolves to a non-public address")
			}
		}
		var last error
		for _, ip := range ips {
			conn, err := (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		if last == nil {
			last = errors.New("logo host has no addresses")
		}
		return nil, last
	}
	return &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != "https" {
			return errors.New("logo redirects must use HTTPS")
		}
		return nil
	}}
}

func fetchLogoResource(ctx context.Context, client *http.Client, address string, limit int64) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("logo URL must use HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dvbbridge-logo-discovery")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("download exceeds size limit")
	}
	return data, nil
}

func logoKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	// Only remove a separated quality suffix; preserve regional and station names.
	for _, suffix := range []string{" uhd", " fhd", " hd", " sd"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, name)
}

func matchLogoChannel(name, country string, channels []catalogueChannel) (string, bool) {
	key := logoKey(name)
	id := ""
	if key == "" {
		return "", false
	}
	for _, c := range channels {
		if c.Country != country || (c.Closed != nil && *c.Closed != "") {
			continue
		}
		names := append([]string{c.Name}, c.AltNames...)
		for _, n := range names {
			if logoKey(n) == key {
				if id != "" && id != c.ID {
					return "", true
				}
				id = c.ID
				break
			}
		}
	}
	return id, false
}

func validateDiscoveredLogo(data []byte, allowSVG bool) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err == nil {
		if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4096 || cfg.Height > 4096 {
			return errors.New("logo dimensions exceed 4096 pixels")
		}
		_, _, err = image.Decode(bytes.NewReader(data))
		return err
	}
	if !allowSVG {
		return errors.New("unsupported or invalid raster image")
	}
	// Picons SVGs are rendered as images and served with a restrictive CSP. Reject
	// active elements, external references and document entity declarations too.
	dec := xml.NewDecoder(bytes.NewReader(data))
	root := false
	depth := 0
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("invalid SVG")
		}
		switch t := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root || t.Name.Local != "svg" || t.Name.Space != "http://www.w3.org/2000/svg" {
					return errors.New("invalid SVG root")
				}
				root = true
			}
			depth++
			switch strings.ToLower(t.Name.Local) {
			case "script", "foreignobject", "iframe", "object", "embed", "image", "audio", "video":
				return errors.New("active SVG content is unsupported")
			}
			for _, attr := range t.Attr {
				name := strings.ToLower(attr.Name.Local)
				value := strings.TrimSpace(attr.Value)
				if strings.HasPrefix(name, "on") || (name == "href" && !strings.HasPrefix(value, "#")) {
					return errors.New("active or external SVG reference")
				}
			}
		case xml.EndElement:
			depth--
		case xml.Directive:
			return errors.New("SVG directives are unsupported")
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return errors.New("invalid SVG text")
			}
		}
	}
	if !root || depth != 0 {
		return errors.New("invalid SVG")
	}
	return nil
}

type piconsCatalogue struct {
	names  map[string]string
	images map[string]string
}

func loadPicons(ctx context.Context, client *http.Client) (piconsCatalogue, error) {
	out := piconsCatalogue{names: map[string]string{}, images: map[string]string{}}
	index, err := fetchLogoResource(ctx, client, piconsIndexURL, 4<<20)
	if err != nil {
		return out, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(index))
	for scanner.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if ok && key != "" && value != "" {
			out.names[key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return out, err
	}
	data, err := fetchLogoResource(ctx, client, piconsTreeURL, 12<<20)
	if err != nil {
		return out, err
	}
	var tree struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(data, &tree); err != nil {
		return out, err
	}
	if tree.Truncated {
		return out, errors.New("picons file index was truncated")
	}
	for _, entry := range tree.Tree {
		path := entry.Path
		if !strings.HasPrefix(path, "build-source/logos/") {
			continue
		}
		file := strings.TrimPrefix(path, "build-source/logos/")
		for _, suffix := range []string{".default.png", ".default.svg"} {
			if strings.HasSuffix(file, suffix) {
				key := strings.TrimSuffix(file, suffix)
				if out.images[key] == "" || suffix == ".default.png" {
					out.images[key] = piconsImageBase + path
				}
			}
		}
	}
	return out, nil
}

func (a *App) discoverLogos(w http.ResponseWriter, r *http.Request) {
	if !requireJSON(w, r) {
		return
	}
	var body struct {
		Country string `json:"country"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		http.Error(w, "Invalid discovery request", 400)
		return
	}
	if strings.TrimSpace(body.Country) == "" {
		body.Country = a.defaultCountry()
	}
	country, err := normalizeCountry(body.Country)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	if !a.logoDiscovery.TryLock() {
		http.Error(w, "Logo discovery is already running", 409)
		return
	}
	defer a.logoDiscovery.Unlock()
	a.mu.RLock()
	channels := append([]Channel(nil), a.state.Channels...)
	a.mu.RUnlock()
	pending := false
	for _, c := range channels {
		if c.Logo == "" {
			pending = true
			break
		}
	}
	if !pending {
		writeJSON(w, 200, map[string]any{"results": []logoDiscoveryResult{}, "warnings": []string{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	client := logoHTTPClient()
	defer client.CloseIdleConnections()
	results, warnings := a.findLogos(ctx, client, channels, country)
	writeJSON(w, 200, map[string]any{"results": results, "warnings": warnings})
}

// findLogos downloads without holding the state lock; saveDiscoveredLogo checks
// again before assigning so a concurrent upload or rescan is respected.
func (a *App) findLogos(ctx context.Context, client *http.Client, channels []Channel, country string) ([]logoDiscoveryResult, []string) {
	results := []logoDiscoveryResult{}
	warnings := []string{}
	var catalogue []catalogueChannel
	var logos []catalogueLogo
	for _, source := range []struct {
		address string
		target  any
	}{{iptvChannelsURL, &catalogue}, {iptvLogosURL, &logos}} {
		data, err := fetchLogoResource(ctx, client, source.address, 20<<20)
		if err == nil {
			err = json.Unmarshal(data, source.target)
		}
		if err != nil {
			warnings = append(warnings, "iptv-org: "+err.Error())
			catalogue = nil
			break
		}
	}
	var picons piconsCatalogue
	loadedPicons := false
	for _, c := range channels {
		if c.Logo != "" {
			continue
		}
		result := logoDiscoveryResult{ID: c.ID, Name: c.Name, Status: "unmatched"}
		if ctx.Err() != nil {
			result.Status = "failed"
			result.Detail = "Discovery timed out or was cancelled"
			results = append(results, result)
			continue
		}
		id, ambiguous := matchLogoChannel(c.Name, country, catalogue)
		if ambiguous {
			result.Status = "ambiguous"
			result.Detail = "Several channels match this name"
			results = append(results, result)
			continue
		}
		var candidates []string
		for _, l := range logos {
			if id != "" && l.Channel == id && l.InUse && l.Feed == "" && (l.Format == "PNG" || l.Format == "JPEG" || l.Format == "GIF") {
				candidates = append(candidates, l.URL)
			}
		}
		var data []byte
		var lastErr error
		// Try alternative raster logos if a host is unavailable.
		for _, address := range candidates {
			data, lastErr = fetchLogoResource(ctx, client, address, 512<<10)
			if lastErr == nil {
				lastErr = validateDiscoveredLogo(data, false)
			}
			if lastErr == nil {
				result.Source = "iptv-org"
				break
			}
			data = nil
		}
		if data == nil && ctx.Err() == nil {
			if !loadedPicons {
				var err error
				picons, err = loadPicons(ctx, client)
				loadedPicons = true
				if err != nil {
					warnings = append(warnings, "picons: "+err.Error())
				}
			}
			if address := picons.images[picons.names[logoKey(c.Name)]]; address != "" {
				data, lastErr = fetchLogoResource(ctx, client, address, 512<<10)
				if lastErr == nil {
					lastErr = validateDiscoveredLogo(data, true)
				}
				if lastErr == nil {
					result.Source = "picons"
				} else {
					data = nil
				}
			}
		}
		if data != nil {
			var err error
			result.Status, err = a.saveDiscoveredLogo(c, data, result.Source)
			if err != nil {
				result.Status = "failed"
				result.Detail = err.Error()
			}
		} else if lastErr != nil {
			result.Status = "failed"
			result.Detail = lastErr.Error()
		}
		results = append(results, result)
	}
	return results, warnings
}

func (a *App) saveDiscoveredLogo(original Channel, data []byte, source string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.state.Channels {
		c := &a.state.Channels[i]
		if c.ID != original.ID {
			continue
		}
		if c.Logo != "" || c.Name != original.Name {
			return "skipped", nil
		}
		logo, err := a.storeLogo(data)
		if err != nil {
			return "", err
		}
		c.Logo, c.LogoSource = logo, source
		if err := a.saveStateLocked(); err != nil {
			c.Logo, c.LogoSource = "", ""
			return "", err
		}
		return "saved", nil
	}
	return "skipped", nil
}
