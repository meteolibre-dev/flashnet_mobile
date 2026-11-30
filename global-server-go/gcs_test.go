package main

import (
	"reflect"
	"testing"
)

func TestRegionalFlashPathRegexes(t *testing.T) {
	blob := "forecasts/2026-11-30/2026-11-30_06-00/forecast_202611301100_sat_ir11.tiff"

	m := forecastNestedRe.FindStringSubmatch(blob)
	if m == nil {
		t.Fatalf("forecastNestedRe failed to match %q", blob)
	}
	if m[1] != "2026-11-30" || m[2] != "2026-11-30_06-00" || m[3] != "202611301100" || m[4] != "sat_ir11" {
		t.Errorf("unexpected groups: %v", m[1:])
	}

	m2 := forecastFileRe.FindStringSubmatch("forecast_202611300900_wind_speed.tiff")
	if m2 == nil || m2[1] != "202611300900" || m2[2] != "wind_speed" {
		t.Errorf("forecastFileRe failed on wind_speed: %v", m2)
	}

	// Legacy compact .tif paths should not match RegionalFlash regexes.
	if forecastNestedRe.MatchString("forecasts/20261130/20261130_0600/forecast_202611300900_sat.tif") {
		t.Error("forecastNestedRe should not match legacy compact .tif path")
	}
}

func TestCogBlobPath(t *testing.T) {
	got := cogBlobPath("202611301100", "radar", "2026-11-30_06-00")
	want := "forecasts/2026-11-30/2026-11-30_06-00/forecast_202611301100_radar.tiff"
	if got != want {
		t.Errorf("cogBlobPath = %q, want %q", got, want)
	}

	// Legacy alias resolves to canonical file band
	gotAlias := cogBlobPath("202611301100", "sat_ch0", "2026-11-30_06-00")
	wantAlias := "forecasts/2026-11-30/2026-11-30_06-00/forecast_202611301100_sat_ir11.tiff"
	if gotAlias != wantAlias {
		t.Errorf("cogBlobPath(alias) = %q, want %q", gotAlias, wantAlias)
	}
}

func TestParseLatestManifest(t *testing.T) {
	payload := []byte(`{
		"model": "RegionalFlashJiT3D",
		"run_id": "2026-11-30_06-00",
		"steps": [
			{
				"step": 1,
				"lead_hours": 3,
				"files": {
					"radar": {"filename": "forecast_202611301100_radar.tiff"},
					"sat_ir11": {"filename": "forecast_202611301100_sat_ir11.tiff"},
					"t2m": {"filename": "forecast_202611300900_t2m.tiff"},
					"wind_speed": {"filename": "forecast_202611300900_wind_speed.tiff"}
				}
			}
		]
	}`)

	runID, tsBands, ok := parseLatestManifest(payload)
	if !ok {
		t.Fatal("parseLatestManifest returned ok=false")
	}
	if runID != "2026-11-30_06-00" {
		t.Errorf("runID = %q, want 2026-11-30_06-00", runID)
	}
	if len(tsBands) != 2 {
		t.Fatalf("expected 2 staggered timestamps, got %d: %v", len(tsBands), tsBands)
	}

	gotObs := logicalBandsFor(tsBands["202611301100"])
	wantObs := []string{"radar", "sat_ir11"}
	if !reflect.DeepEqual(gotObs, wantObs) {
		t.Errorf("obs bands = %v, want %v", gotObs, wantObs)
	}

	gotCerra := logicalBandsFor(tsBands["202611300900"])
	wantCerra := []string{"t2m", "wind_speed"}
	if !reflect.DeepEqual(gotCerra, wantCerra) {
		t.Errorf("cerra bands = %v, want %v", gotCerra, wantCerra)
	}
}
