package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCountryDefaults(t *testing.T) {
	for _, tc := range []struct{ input, want string }{{"", "ES"}, {"es", "ES"}, {" gb ", "GB"}, {"DE", "DE"}} {
		got, err := normalizeCountry(tc.input)
		if err != nil || got != tc.want {
			t.Fatalf("normalizeCountry(%q) = %q, %v", tc.input, got, err)
		}
	}
	for _, input := range []string{"Spain", "E", "12", "E<"} {
		if _, err := normalizeCountry(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	for _, country := range []string{"", "GB"} {
		a := testApp(t)
		a.country = country
		want := country
		if want == "" {
			want = "ES"
		}
		if a.defaultCountry() != want {
			t.Fatal("incorrect application default")
		}
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if !strings.Contains(w.Body.String(), `id="logo-country" value="`+want+`"`) || strings.Contains(w.Body.String(), "{{country}}") {
			t.Fatal("country missing from UI", country)
		}
	}
}
