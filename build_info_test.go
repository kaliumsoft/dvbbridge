package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildInfoInTitle(t *testing.T) {
	oldCommit, oldDate := gitCommit, buildDate
	t.Cleanup(func() { gitCommit, buildDate = oldCommit, oldDate })
	gitCommit, buildDate = "abc123<", "2026-11-27T18:00:00Z"
	w := httptest.NewRecorder()
	testApp(t).handler().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<span class=\"build-info\">abc123&lt; · built 2026-11-27T18:00:00Z</span>") {
		t.Fatal("missing or unescaped build metadata")
	}
}
