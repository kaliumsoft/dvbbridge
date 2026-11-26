package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// Opt-in integration check; normal tests use fixtures and never need Internet.
func TestLiveLogoSources(t *testing.T) {
	if os.Getenv("DVBBRIDGE_TEST_LIVE_LOGOS") != "1" {
		t.Skip("set DVBBRIDGE_TEST_LIVE_LOGOS=1 to check upstream sources")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client := logoHTTPClient()
	defer client.CloseIdleConnections()
	a := testApp(t)
	a.state.Channels = []Channel{{ID: "1", Name: "La 1 HD"}, {ID: "2", Name: "Antena 3 HD"}, {ID: "3", Name: "TV3"}}
	results, warnings := a.findLogos(ctx, client, a.state.Channels, "ES")
	for _, warning := range warnings {
		t.Log(warning)
	}
	for _, result := range results {
		t.Logf("%+v", result)
		if result.Status != "saved" {
			t.Errorf("%s: %s", result.Name, result.Status)
		}
	}
	picons, err := loadPicons(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	address := picons.images[picons.names["esport3"]]
	if address == "" {
		t.Fatal("picons Esport3 mapping missing")
	}
	data, err := fetchLogoResource(ctx, client, address, 512<<10)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateDiscoveredLogo(data, true); err != nil {
		t.Fatal("picons Esport3 image", err)
	}
	t.Log("picons Esport3 image downloaded and validated")
}
