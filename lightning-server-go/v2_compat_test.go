package main

import (
	"sync"
	"testing"
)

func resetBucketConfigForTest(baseURL, schema string) func() {
	origURL := BucketBaseURL
	origSchema := ForecastSchema
	origBucket := gcsBucketName
	origPrefix := gcsForecastPrefix

	BucketBaseURL = baseURL
	ForecastSchema = schema
	gcsBucketNameOnce = sync.Once{}
	gcsBucketName = ""
	gcsForecastPrefix = ""

	return func() {
		BucketBaseURL = origURL
		ForecastSchema = origSchema
		gcsBucketNameOnce = sync.Once{}
		gcsBucketName = origBucket
		gcsForecastPrefix = origPrefix
	}
}

func TestParseBucketBaseURL(t *testing.T) {
	cases := []struct {
		raw        string
		wantBucket string
		wantPrefix string
	}{
		{"gs://inference_result_meteolibre_forecast/forecasts", "inference_result_meteolibre_forecast", "forecasts"},
		{"gs://inference_result_meteolibre_forecast/forecasts_v2/", "inference_result_meteolibre_forecast", "forecasts_v2"},
		{"gs://inference_result_meteolibre_forecast/nested/path/", "inference_result_meteolibre_forecast", "nested/path"},
		{"https://storage.googleapis.com/inference_result_meteolibre_forecast/forecasts_v2/", "inference_result_meteolibre_forecast", "forecasts_v2"},
		{"gs://inference_result_meteolibre_forecast", "inference_result_meteolibre_forecast", "forecasts"},
		{"inference_result_meteolibre_forecast", "inference_result_meteolibre_forecast", "forecasts"},
	}

	for _, tc := range cases {
		b, p := parseBucketBaseURL(tc.raw)
		if b != tc.wantBucket || p != tc.wantPrefix {
			t.Errorf("parseBucketBaseURL(%q) = (%q, %q), want (%q, %q)",
				tc.raw, b, p, tc.wantBucket, tc.wantPrefix)
		}
	}
}

func TestBandMappingAndCOGURLs(t *testing.T) {
	t.Run("v2 prefix auto-detected", func(t *testing.T) {
		defer resetBucketConfigForTest("gs://inference_result_meteolibre_forecast/forecasts_v2/", "")()

		if got := effectiveForecastSchema(); got != "v2" {
			t.Fatalf("schema = %q, want v2", got)
		}

		cases := []struct {
			band     string
			wantFile string
		}{
			{"radar", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_radar.tiff"},
			{"lightning", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_lightning.tiff"},
			{"sat_ch0", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_vis06.tiff"},
			{"vis06", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_vis06.tiff"},
			{"sat_ch1", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_ir105.tiff"},
			{"ir105", "/vsigs/inference_result_meteolibre_forecast/forecasts_v2/2026-12-17/2026-12-17_14-00_europe/forecast_202612171410_ir105.tiff"},
		}
		for _, tc := range cases {
			got := getCOGUrl("202612171410", tc.band, "2026-12-17_14-00_europe")
			if got != tc.wantFile {
				t.Errorf("getCOGUrl(%q) = %q, want %q", tc.band, got, tc.wantFile)
			}
		}
	})

	t.Run("v1 prefix backward compatible", func(t *testing.T) {
		defer resetBucketConfigForTest("gs://inference_result_meteolibre_forecast/forecasts", "")()

		if got := effectiveForecastSchema(); got != "v1" {
			t.Fatalf("schema = %q, want v1", got)
		}

		got := getCOGUrl("202612171040", "sat_ch1", "2026-12-17_10-30_europe")
		want := "/vsigs/inference_result_meteolibre_forecast/forecasts/2026-12-17/2026-12-17_10-30_europe/forecast_202612171040_sat_ch1.tiff"
		if got != want {
			t.Errorf("getCOGUrl(v1 sat_ch1) = %q, want %q", got, want)
		}
		// Alias on v1 resolves to v1 file name
		gotAlias := getCOGUrl("202612171040", "ir105", "2026-12-17_10-30_europe")
		if gotAlias != want {
			t.Errorf("getCOGUrl(v1 ir105) = %q, want %q", gotAlias, want)
		}
	})

	t.Run("explicit schema override", func(t *testing.T) {
		defer resetBucketConfigForTest("gs://inference_result_meteolibre_forecast/custom_prefix", "v2")()

		if got := gcsBandName("sat_ch0"); got != "vis06" {
			t.Errorf("gcsBandName(sat_ch0) = %q, want vis06", got)
		}
		if got := canonicalBand("ir105"); got != "sat_ch1" {
			t.Errorf("canonicalBand(ir105) = %q, want sat_ch1", got)
		}
	})
}

func TestRadarAndLightningNoiseCutoffs(t *testing.T) {
	origRadar := RadarMinDBZ
	origLi := LightningMinVal
	RadarMinDBZ = 0.5
	LightningMinVal = 0.05
	defer func() {
		RadarMinDBZ = origRadar
		LightningMinVal = origLi
	}()

	// Radar: <= 0.5 dBZ must be transparent; > 0.5 dBZ must be opaque
	radarData := []float32{
		0.0, 0.005, 0.05, 0.49,
		0.5, 0.51, 15.0, 35.0,
		0.0, 0.0, 0.0, 0.0,
		0.0, 0.0, 0.0, 0.0,
	}
	tb := renderTile(radarData, "radar", nil, 4)
	if tb == nil {
		t.Fatal("renderTile returned nil for radar")
	}
	for i := 0; i <= 4; i++ {
		if a := tb.rgba[i*4+3]; a != 0 {
			t.Errorf("radar[%d] (%.3f dBZ) alpha = %d, want 0 (transparent)", i, radarData[i], a)
		}
	}
	for i := 5; i <= 7; i++ {
		if a := tb.rgba[i*4+3]; a == 0 {
			t.Errorf("radar[%d] (%.3f dBZ) alpha = 0, want opaque", i, radarData[i])
		}
	}
	// Preview path matches tile path
	prevRGBA := generatePreviewRGBA(radarData, "radar", nil, 4, 4)
	for i := 0; i <= 4; i++ {
		if a := prevRGBA[i*4+3]; a != 0 {
			t.Errorf("preview radar[%d] (%.3f dBZ) alpha = %d, want 0", i, radarData[i], a)
		}
	}
	for i := 5; i <= 7; i++ {
		if a := prevRGBA[i*4+3]; a == 0 {
			t.Errorf("preview radar[%d] (%.3f dBZ) alpha = 0, want opaque", i, radarData[i])
		}
	}

	// Lightning: < 0.05 must be transparent; >= 0.05 must be visible
	liData := []float32{
		0.0, 0.001, 0.02, 0.049,
		0.05, 0.5, 1.5, 3.0,
		0.0, 0.0, 0.0, 0.0,
		0.0, 0.0, 0.0, 0.0,
	}
	ltb := renderTile(liData, "lightning", nil, 4)
	if ltb == nil {
		t.Fatal("renderTile returned nil for lightning")
	}
	for i := 0; i <= 3; i++ {
		if a := ltb.rgba[i*4+3]; a != 0 {
			t.Errorf("lightning[%d] (%.3f) alpha = %d, want 0", i, liData[i], a)
		}
	}
	for i := 4; i <= 7; i++ {
		if a := ltb.rgba[i*4+3]; a == 0 {
			t.Errorf("lightning[%d] (%.3f) alpha = 0, want visible", i, liData[i])
		}
	}
}

func TestBandAliasRenderIdentical(t *testing.T) {
	data := []float32{
		5, 20, 45, 60,
		80, 100, 1, 10,
		0, 3, 12, 77,
		15, 55, 90, 115,
	}
	for _, pair := range [][2]string{{"sat_ch0", "vis06"}, {"sat_ch1", "ir105"}} {
		a := renderTile(data, pair[0], nil, 4)
		b := renderTile(data, pair[1], nil, 4)
		if a == nil || b == nil {
			t.Fatalf("renderTile returned nil for %v", pair)
		}
		for i := 0; i < len(data)*4; i++ {
			if a.rgba[i] != b.rgba[i] {
				t.Fatalf("%s vs %s differed at byte %d: %d vs %d", pair[0], pair[1], i, a.rgba[i], b.rgba[i])
			}
		}
	}
}
