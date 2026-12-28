package main

import (
	"bytes"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelLogo(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1.2.3", Name: "TV", Enabled: true}}
	h := a.handler()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, mt string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(data))
		r.Header.Set("Content-Type", mt)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	endpoint := "/api/channels/1.2.3/logo"
	for _, tc := range []struct {
		mt   string
		data []byte
		code int
	}{
		{"text/plain", b.Bytes(), 415},
		{"image/png", []byte("invalid"), 400},
		{"image/jpeg", b.Bytes(), 400},
		{"image/png", make([]byte, (512<<10)+1), 413},
	} {
		if w := request("PUT", endpoint, tc.mt, tc.data); w.Code != tc.code {
			t.Fatalf("invalid upload: %d %s", w.Code, w.Body.String())
		}
	}
	if w := request("PUT", endpoint, "image/png", b.Bytes()); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	logo := a.state.Channels[0].Logo
	var saved State
	if err := readJSON(a.dataDir+"/state.json", &saved); err != nil || saved.Channels[0].Logo != logo {
		t.Fatal("logo not persisted", err)
	}
	if got := mergeChannels(saved.Channels, []Channel{{ID: "1.2.3"}}, nil); got[0].Logo != logo {
		t.Fatal("rescan lost logo")
	}
	if w := request("GET", logo, "", nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), b.Bytes()) {
		t.Fatal("logo not served", w.Code)
	}
	if w := request("GET", "/xmltv.xml", "", nil); !strings.Contains(w.Body.String(), `<icon src="`+a.base+logo+`"`) {
		t.Fatal(w.Body.String())
	}
	a.authUser, a.authPass = "admin", "secret"
	h = a.handler()
	if w := request("PUT", endpoint, "image/png", b.Bytes()); w.Code != 401 {
		t.Fatal("upload not protected", w.Code)
	}
	if w := request("GET", logo, "", nil); w.Code != 200 {
		t.Fatal("guide logo needs credentials", w.Code)
	}
	a.authUser = ""
	h = a.handler()
	if w := request("DELETE", endpoint, "text/plain", nil); w.Code != 415 {
		t.Fatal("delete accepts form content", w.Code)
	}
	if w := request("DELETE", endpoint, "application/json", []byte("{}")); w.Code != 200 || a.state.Channels[0].Logo != "" {
		t.Fatal("remove failed", w.Code)
	}
	if w := request("GET", "/xmltv.xml", "", nil); strings.Contains(w.Body.String(), "<icon") {
		t.Fatal("removed icon still in guide")
	}
	if w := request("PUT", "/api/channels/missing/logo", "image/png", b.Bytes()); w.Code != 404 {
		t.Fatal("unknown channel", w.Code)
	}
}

// Finding 21: Content-Type parameters must be parsed, not rejected with 415.
func TestLogoContentTypeWithParameters(t *testing.T) {
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1.2.3", Name: "TV", Enabled: true}}
	h := a.handler()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("PUT", "/api/channels/1.2.3/logo", bytes.NewReader(b.Bytes()))
	r.Header.Set("Content-Type", "image/png; charset=binary")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("content type with parameters: %d %s", w.Code, w.Body.String())
	}
}

// Finding 20: storeLogo must durably write the exact bytes (fsync before rename).
func TestStoreLogoDurable(t *testing.T) {
	a := testApp(t)
	data := []byte("logo-bytes")
	logo, err := a.storeLogo(data)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(a.dataDir, "logos", filepath.Base(logo)))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("stored logo mismatch: %v %v", err, got)
	}
}
