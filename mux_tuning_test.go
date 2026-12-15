package main

import (
	"encoding/json"
	"testing"
)

func TestMuxTuneProperties(t *testing.T) {
	for _, tc := range []struct {
		name, system, modulation, fec string
		wantMod, wantFEC              uint32
	}{
		{"defaults", "DVB-T", "", "", 6, 9},
		{"explicit auto", "DVB-T2", "AUTO", "AUTO", 6, 9},
		{"terrestrial", "DVB-T", "64QAM", "2/3", 3, 2},
		{"terrestrial2", "DVB-T2", "256QAM", "2/3", 5, 2},
		{"qpsk", "DVB-T", "QPSK", "1/2", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Mux{Frequency: 634000000, System: tc.system, Modulation: tc.modulation, FEC: tc.fec}
			props, err := m.tuneProperties()
			if err != nil {
				t.Fatal(err)
			}
			values := map[uint32]uint32{}
			for _, p := range props {
				values[p[0]] = p[1]
			}
			if values[dtvModulation] != tc.wantMod || values[dtvCodeRateHP] != tc.wantFEC || values[dtvCodeRateLP] != fecAuto {
				t.Fatalf("unexpected properties: %v", props)
			}
			if tc.system == "DVB-T2" {
				if v, ok := values[dtvInnerFEC]; !ok || v != tc.wantFEC {
					t.Fatalf("missing inner FEC: %v", props)
				}
			}
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var restored Mux
			if err := json.Unmarshal(data, &restored); err != nil {
				t.Fatal(err)
			}
			if restored.Modulation != m.Modulation || restored.FEC != m.FEC {
				t.Fatalf("lost tuning values: %s", data)
			}
		})
	}
}

func TestMuxRejectsInvalidTuning(t *testing.T) {
	for _, m := range []Mux{
		{System: "DVB-T", Modulation: "invalid"},
		{System: "DVB-T2", FEC: "invalid"},
		{System: "DVB-T", Modulation: "256QAM"},
		{System: "DVB-T", FEC: "3/5"},
		{System: "DVB-T", FEC: "4/5"},
		{System: "DVB-T2", FEC: "7/8"},
	} {
		m.Frequency = 490000000
		if _, err := normalizeMuxes([]Mux{m}); err == nil {
			t.Errorf("accepted invalid mux: %+v", m)
		}
		if _, err := m.tuneProperties(); err == nil {
			t.Errorf("generated properties for invalid mux: %+v", m)
		}
	}
}

func TestLocalMuxFile(t *testing.T) {
	muxes, err := readMuxes("testdata/muxes.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(muxes) != 9 {
		t.Fatalf("got %d muxes", len(muxes))
	}
	for _, m := range muxes {
		if m.FEC != "2/3" {
			t.Errorf("unexpected FEC: %+v", m)
		}
	}
}
