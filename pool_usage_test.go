package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestTunerUsesAndRelease(t *testing.T) {
	a := testApp(t)
	p := a.pool
	p.linger = time.Hour
	h := a.handler()
	stop := func(path string, json bool, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", path, nil)
		if json {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("stop: %d %s, want %d", w.Code, w.Body.String(), want)
		}
	}
	path := "/api/tuners/0/0/stop"
	for _, use := range []string{"epg", "scan"} {
		sub, err := p.Acquire(context.Background(), Mux{Frequency: 1}, use, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if st := p.Status()[0]; st.Viewers != 0 || !reflect.DeepEqual(st.Uses, []string{use}) {
			t.Fatalf("background status: %+v", st)
		}
		viewer, err := p.Acquire(context.Background(), Mux{Frequency: 1}, "stream", time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if st := p.Status()[0]; st.Viewers != 1 || !reflect.DeepEqual(st.Uses, []string{"stream", use}) {
			t.Fatalf("shared status: %+v", st)
		}
		stop(path, true, http.StatusConflict)
		if sub.sess.ctx.Err() != nil {
			t.Fatal("stopped active viewer")
		}
		p.Release(viewer)
		stop(path, false, http.StatusUnsupportedMediaType)
		if sub.sess.ctx.Err() != nil {
			t.Fatal("stopped without JSON header")
		}
		stop(path, true, http.StatusNoContent)
		select {
		case <-sub.sess.done:
		case <-time.After(time.Second):
			t.Fatal("tuner did not close")
		}
		p.Release(sub)
	}
	viewer, err := p.Acquire(context.Background(), Mux{Frequency: 1}, "stream", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	p.Release(viewer)
	if st := p.Status()[0]; !reflect.DeepEqual(st.Uses, []string{"reconnect"}) {
		t.Fatalf("linger status: %+v", st)
	}
	stop(path, true, http.StatusNoContent)
	select {
	case <-viewer.sess.done:
	case <-time.After(time.Second):
		t.Fatal("lingering tuner did not close")
	}
	if st := p.Status()[0]; st.Busy || len(st.Uses) != 0 {
		t.Fatalf("idle status: %+v", st)
	}
	stop(path, true, http.StatusNoContent)
	stop("/api/tuners/99/0/stop", true, http.StatusConflict)
	stop("/api/tuners/no/0/stop", true, http.StatusBadRequest)
}
