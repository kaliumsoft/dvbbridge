package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type logoRoundTrip func(*http.Request) (*http.Response, error)

func (f logoRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLogoNameMatching(t *testing.T) {
	closed := "2020-01-01"
	catalogue := []catalogueChannel{
		{ID: "La1.es", Name: "La 1", Country: "ES", AltNames: []string{"TVE 1"}},
		{ID: "La1.mx", Name: "La 1", Country: "MX"},
		{ID: "old.es", Name: "La 1", Country: "ES", Closed: &closed},
	}
	for _, name := range []string{"LA 1 HD", "TVE-1", "La 1"} {
		if id, ambiguous := matchLogoChannel(name, "ES", catalogue); id != "La1.es" || ambiguous {
			t.Fatal(name, id, ambiguous)
		}
	}
	if id, _ := matchLogoChannel("La 1 Catalunya", "ES", catalogue); id != "" {
		t.Fatal("regional name collapsed", id)
	}
	catalogue = append(catalogue, catalogueChannel{ID: "another.es", Name: "La 1", Country: "ES"})
	if _, ambiguous := matchLogoChannel("La 1", "ES", catalogue); !ambiguous {
		t.Fatal("ambiguous match accepted")
	}
}

func TestDiscoverLogosPriorityFallbackAndPersistence(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{
		{ID: "1", Name: "La 1 HD", Enabled: true},
		{ID: "2", Name: "Esport 3", Enabled: true},
		{ID: "3", Name: "Uploaded", Logo: "/logos/existing"},
		{ID: "4", Name: "Unknown"},
		{ID: "5", Name: "Duplicate"},
	}
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"><path fill="#fff" d="M0 0h32v32z"/></svg>`
	requests := map[string]int{}
	fixtures := map[string]string{
		iptvChannelsURL:           `[{"id":"La1.es","name":"La 1","country":"ES"},{"id":"a.es","name":"Duplicate","country":"ES"},{"id":"b.es","name":"Duplicate","country":"ES"}]`,
		iptvLogosURL:              `[{"channel":"La1.es","in_use":false,"format":"PNG","url":"https://images.test/old"},{"channel":"La1.es","in_use":true,"feed":"Canarias","format":"PNG","url":"https://images.test/regional"},{"channel":"La1.es","in_use":true,"format":"PNG","url":"https://images.test/broken"},{"channel":"La1.es","in_use":true,"format":"PNG","url":"https://images.test/la1"}]`,
		"https://images.test/la1": pngData.String(),
		piconsIndexURL:            "la1=tvela1\nesport3=esport3\nunknown=missing\nduplicate=duplicate\n",
		piconsTreeURL:             `{"tree":[{"path":"build-source/logos/esport3.default.svg"},{"path":"build-source/logos/tvela1.default.svg"}]}`,
		piconsImageBase + "build-source/logos/esport3.default.svg": svg,
	}
	client := &http.Client{Transport: logoRoundTrip(func(r *http.Request) (*http.Response, error) {
		address := r.URL.String()
		requests[address]++
		data, ok := fixtures[address]
		code := 200
		if !ok {
			code = 404
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})}
	results, warnings := a.findLogos(context.Background(), client, a.state.Channels, "ES")
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	if len(results) != 4 || results[0].Status != "saved" || results[0].Source != "iptv-org" || results[1].Status != "saved" || results[1].Source != "picons" || results[2].Status != "unmatched" || results[3].Status != "ambiguous" {
		t.Fatalf("results: %+v", results)
	}
	if requests[piconsImageBase+"build-source/logos/tvela1.default.svg"] != 0 || requests["https://images.test/old"] != 0 || requests["https://images.test/regional"] != 0 {
		t.Fatal("wrong candidate used", requests)
	}
	if requests[piconsIndexURL] != 1 || requests[piconsTreeURL] != 1 {
		t.Fatal("picons fetched more than once")
	}
	var saved State
	if err := readJSON(a.dataDir+"/state.json", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Channels[0].LogoSource != "iptv-org" || saved.Channels[1].LogoSource != "picons" || saved.Channels[2].Logo != "/logos/existing" {
		t.Fatal(saved.Channels)
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", saved.Channels[1].Logo, nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("SVG response", w.Code, w.Header())
	}
	// A logo uploaded during discovery wins over the downloaded candidate.
	if status, err := a.saveDiscoveredLogo(Channel{ID: "3", Name: "Uploaded"}, pngData.Bytes(), "picons"); status != "skipped" || err != nil {
		t.Fatal(status, err)
	}
}

func TestDiscoveryValidationAndGuard(t *testing.T) {
	for _, svg := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><use href="https://example.org/a"/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
		`<!DOCTYPE svg><svg xmlns="http://www.w3.org/2000/svg"/>`,
		`<html/>`,
	} {
		if validateDiscoveredLogo([]byte(svg), true) == nil {
			t.Fatal("accepted unsafe SVG", svg)
		}
	}
	a := testApp(t)
	h := a.handler()
	for _, tc := range []struct {
		body, mt string
		code     int
	}{
		{`{}`, "text/plain", 415}, {`{`, "application/json", 400}, {`{"country":"Spain"}`, "application/json", 400},
	} {
		r := httptest.NewRequest("POST", "/api/logos/discover", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.mt)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	a.logoDiscovery.Lock()
	r := httptest.NewRequest("POST", "/api/logos/discover", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	a.logoDiscovery.Unlock()
	if w.Code != 409 {
		t.Fatal("concurrent discovery allowed", w.Code)
	}
	a.authUser, a.authPass = "admin", "secret"
	w = httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("discovery is not protected", w.Code)
	}
}

func TestLogoDownloadBoundsAndErrors(t *testing.T) {
	client := &http.Client{Transport: logoRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("12345"))}, nil
	})}
	if _, err := fetchLogoResource(context.Background(), client, "https://images.test/logo", 4); err == nil {
		t.Fatal("oversized response accepted")
	}
	for _, address := range []string{"http://images.test/logo", "file:///tmp/test", "https://user:pass@images.test/logo"} {
		if _, err := fetchLogoResource(context.Background(), client, address, 20); err == nil {
			t.Fatal("invalid URL accepted", address)
		}
	}
	protected := logoHTTPClient()
	defer protected.CloseIdleConnections()
	if _, err := fetchLogoResource(context.Background(), protected, "https://127.0.0.1/logo", 20); err == nil {
		t.Fatal("loopback download accepted")
	}
}

func TestDiscoveryUpstreamFailureAndSaveRollback(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1", Name: "Esport 3"}}
	svg := `<svg xmlns="http://www.w3.org/2000/svg"/>`
	client := &http.Client{Transport: logoRoundTrip(func(r *http.Request) (*http.Response, error) {
		code, data := 200, ""
		switch r.URL.String() {
		case iptvChannelsURL:
			code = 503
		case piconsIndexURL:
			data = "esport3=esport3\n"
		case piconsTreeURL:
			data = `{"tree":[{"path":"build-source/logos/esport3.default.svg"}]}`
		case piconsImageBase + "build-source/logos/esport3.default.svg":
			data = svg
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})}
	results, warnings := a.findLogos(context.Background(), client, a.state.Channels, "ES")
	if len(warnings) != 1 || len(results) != 1 || results[0].Source != "picons" || results[0].Status != "saved" {
		t.Fatalf("%+v %v", results, warnings)
	}
	// Existing logos make discovery an offline no-op.
	r := httptest.NewRequest("POST", "/api/logos/discover", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"results":[]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	a.state.Channels[0].Logo = ""
	a.state.Channels[0].LogoSource = ""
	// A directory at state.json forces the persistence step to fail.
	if err := os.Remove(a.dataDir + "/state.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.dataDir+"/state.json", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := a.saveDiscoveredLogo(a.state.Channels[0], []byte(svg), "picons"); err == nil {
		t.Fatal("save failure ignored")
	}
	if a.state.Channels[0].Logo != "" || a.state.Channels[0].LogoSource != "" {
		t.Fatal("state not rolled back")
	}
}
