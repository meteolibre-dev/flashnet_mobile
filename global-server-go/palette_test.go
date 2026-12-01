package main

import (
	"math"
	"testing"
)

// TestRadarRainLUT checks that the radar band LUT (dBZ-stretched over
// 5–65 dBZ) reproduces lightning-server-go's colorbar: dBZ → mm/h via the
// Marshall-Palmer Z-R relation → log-mapped RAIN_CLASSES lookup.
func TestRadarRainLUT(t *testing.T) {
	cfg, ok := BANDS["radar"]
	if !ok {
		t.Fatal("radar band missing")
	}
	if cfg.Colormap != "radar_rain" {
		t.Fatalf("radar colormap = %q, want radar_rain", cfg.Colormap)
	}
	lut, ok := PrecomputedColormaps["radar"]
	if !ok {
		t.Fatal("radar LUT not built")
	}

	cases := []struct {
		dbz  float64
		want [4]byte
	}{
		{10, [4]byte{51, 170, 207, 255}}, // blue
		{20, [4]byte{3, 237, 1, 255}},    // green
		{40, [4]byte{241, 148, 2, 255}},  // orange
		{55, [4]byte{172, 0, 0, 255}},    // dark red
		{65, [4]byte{151, 45, 152, 255}}, // deep purple
	}
	for _, tc := range cases {
		idx := int((tc.dbz - cfg.Min) / (cfg.Max - cfg.Min) * 255)
		if got := (*lut)[idx]; got != tc.want {
			t.Errorf("LUT[%d] (%.1f dBZ) = %v, want %v", idx, tc.dbz, got, tc.want)
		}
	}
}

// TestSatIR11Polarity verifies that sat_ir11 (-98..+54°C, Meteologix enhanced
// IR scale) puts cold cloud tops (≤ -15°C) on the colored spectral/purple ramp
// and warm surfaces/low clouds (≥ -14.5°C) on the white→black greyscale ramp.
func TestSatIR11Polarity(t *testing.T) {
	cfg, ok := BANDS["sat_ir11"]
	if !ok {
		t.Fatal("sat_ir11 band missing")
	}
	if cfg.Min != -98 || cfg.Max != 54 {
		t.Fatalf("sat_ir11 range = [%v, %v], want [-98, 54]", cfg.Min, cfg.Max)
	}
	lut, ok := PrecomputedColormaps["sat_ir11"]
	if !ok {
		t.Fatal("sat_ir11 LUT not built")
	}

	assertNear := func(label string, got, want [4]byte, tol int) {
		t.Helper()
		for ch := 0; ch < 4; ch++ {
			diff := int(got[ch]) - int(want[ch])
			if diff < 0 {
				diff = -diff
			}
			if diff > tol {
				t.Errorf("%s = %v, want ~%v (channel %d diff %d > %d)", label, got, want, ch, diff, tol)
				return
			}
		}
	}

	// Coldest extreme (-98°C, idx 0) → dark grey overshooting core (#726D6C..#878382)
	cold0 := (*lut)[0]
	assertNear("sat_ir11[-98°C]", cold0, [4]byte{0x7C, 0x78, 0x77, 255}, 12)

	// Warmest extreme (+54°C, idx 255) → near-black (#111111)
	warm255 := (*lut)[255]
	wantWarm255 := [4]byte{0x11, 0x11, 0x11, 255}
	if warm255 != wantWarm255 {
		t.Errorf("sat_ir11[+54°C] = %v, want warmest grey %v", warm255, wantWarm255)
	}

	// Key physical °C anchors along the colorbar
	anchors := []struct {
		tempC float64
		want  [4]byte
		tol   int
	}{
		{-72.5, [4]byte{0x67, 0x17, 0x5E, 255}, 12}, // deep purple
		{-60.5, [4]byte{0xD5, 0x63, 0x36, 255}, 14}, // red-orange
		{-49.5, [4]byte{0xE7, 0xFC, 0x57, 255}, 12}, // bright yellow
		{-40.5, [4]byte{0x8D, 0xF6, 0x53, 255}, 12}, // vivid green
		{-28.5, [4]byte{0x2D, 0x54, 0xAF, 255}, 12}, // cobalt blue
		{-17.5, [4]byte{0x7A, 0xFC, 0xFA, 255}, 20}, // bright cyan
		{-14.5, [4]byte{0xFE, 0xFE, 0xFE, 255}, 12}, // pure white greyscale start
		{0.0, [4]byte{0xB6, 0xB6, 0xB6, 255}, 10},   // light grey at 0°C
		{30.0, [4]byte{0x52, 0x52, 0x52, 255}, 10},  // dark grey at +30°C
	}
	for _, tc := range anchors {
		idx := int(math.Round((tc.tempC - cfg.Min) / (cfg.Max - cfg.Min) * 255.0))
		assertNear("sat_ir11", (*lut)[idx], tc.want, tc.tol)
	}

	// Warm European surface (+15°C) must be greyscale (R ≈ G ≈ B)
	idx15 := int(math.Round((15.0 - cfg.Min) / (cfg.Max - cfg.Min) * 255.0))
	c15 := (*lut)[idx15]
	if abs64(float64(c15[0])-float64(c15[1])) > 2 || abs64(float64(c15[1])-float64(c15[2])) > 2 {
		t.Errorf("sat_ir11[+15°C] = %v, expected warm greyscale pixel", c15)
	}

	// Deep convective cloud top (-50°C) must be in the saturated spectral segment
	idxM50 := int(math.Round((-50.0 - cfg.Min) / (cfg.Max - cfg.Min) * 255.0))
	cM50 := (*lut)[idxM50]
	maxDiff := math.Max(
		math.Max(abs64(float64(cM50[0])-float64(cM50[1])), abs64(float64(cM50[1])-float64(cM50[2]))),
		abs64(float64(cM50[0])-float64(cM50[2])),
	)
	if maxDiff < 30 {
		t.Errorf("sat_ir11[-50°C] = %v, expected saturated spectral color", cM50)
	}
}

// TestTemperatureAndWindLUTs verifies t2m (-40..+50°C) and wind_speed
// (0..140 km/h rendered from m/s rasters) LUTs and opaque min-clamping.
func TestTemperatureAndWindLUTs(t *testing.T) {
	t2mCfg := BANDS["t2m"]
	if t2mCfg == nil || t2mCfg.colormap == nil {
		t.Fatal("t2m LUT not built")
	}
	if t2mCfg.Min != -40 || t2mCfg.Max != 50 {
		t.Fatalf("t2m range = [%v, %v], want [-40, 50]", t2mCfg.Min, t2mCfg.Max)
	}

	assertNearRGBA := func(label string, got, want [4]byte, tol int) {
		t.Helper()
		for ch := 0; ch < 4; ch++ {
			diff := int(got[ch]) - int(want[ch])
			if diff < 0 {
				diff = -diff
			}
			if diff > tol {
				t.Errorf("%s = %v, want ~%v (channel %d diff %d > %d)", label, got, want, ch, diff, tol)
				return
			}
		}
	}

	// Temperature anchor spot checks (within 1 LUT quantization step ≈ 0.35°C)
	t2mCases := []struct {
		tempC float64
		want  [4]byte
		tol   int
	}{
		{-40, [4]byte{0xD6, 0x4A, 0xD6, 255}, 0}, // exact min endpoint
		{-20, [4]byte{0x13, 0x32, 0xB2, 255}, 8}, // deep cold blue
		{0, [4]byte{0xD9, 0xF5, 0xF5, 255}, 8},   // icy cyan at 0°C
		{10, [4]byte{0x34, 0xB4, 0x00, 255}, 10}, // green
		{18, [4]byte{0xFF, 0xCE, 0x00, 255}, 10}, // yellow
		{30, [4]byte{0xE6, 0x34, 0x00, 255}, 10}, // hot orange-red
		{50, [4]byte{0x78, 0x78, 0x78, 255}, 0},  // exact max endpoint
	}
	for _, tc := range t2mCases {
		idx := int(math.Round((tc.tempC - t2mCfg.Min) / (t2mCfg.Max - t2mCfg.Min) * 255.0))
		got := (*t2mCfg.colormap)[idx]
		assertNearRGBA("t2m", got, tc.want, tc.tol)
	}

	// Wind speed anchor spot checks (rasters in m/s, stops in km/h)
	windCfg := BANDS["wind_speed"]
	if windCfg == nil || windCfg.colormap == nil {
		t.Fatal("wind_speed LUT not built")
	}
	if windCfg.Colormap != "wind" {
		t.Fatalf("wind_speed colormap = %q, want wind", windCfg.Colormap)
	}
	windCases := []struct {
		kmh  float64
		want [4]byte
		tol  int
	}{
		{0, [4]byte{0xFA, 0xFC, 0xFE, 255}, 0},   // exact calm endpoint
		{10, [4]byte{0x39, 0xD0, 0xB8, 255}, 12}, // teal (2.78 m/s)
		{20, [4]byte{0xF1, 0xE5, 0x1E, 255}, 10}, // yellow (5.56 m/s)
		{40, [4]byte{0xFB, 0x4D, 0x2C, 255}, 10}, // red-orange (11.11 m/s)
		{60, [4]byte{0xEB, 0x3C, 0xDC, 255}, 10}, // magenta (16.67 m/s)
		{95, [4]byte{0x55, 0x22, 0x88, 255}, 12}, // deep violet (26.39 m/s)
		{102, [4]byte{0xA5, 0xA5, 0xFF, 255}, 0}, // flat plateau 100..105 km/h
		{140, [4]byte{0x3C, 0x3C, 0xCC, 255}, 0}, // exact max endpoint (38.89 m/s)
	}
	for _, tc := range windCases {
		ms := tc.kmh / 3.6
		idx := int(math.Round((ms - windCfg.Min) / (windCfg.Max - windCfg.Min) * 255.0))
		if idx > 255 {
			idx = 255
		}
		got := (*windCfg.colormap)[idx]
		assertNearRGBA("wind_speed", got, tc.want, tc.tol)
	}

	// Render check: values below Min stay opaque for t2m, wind_speed, sat_ir11,
	// while radar renders dry values (< 5 dBZ) transparent and NaN grey.
	data := []float32{-50, 0, float32(math.NaN())}
	nodataMask := []bool{false, false, true}

	t2mRGBA := make([]byte, len(data)*4)
	renderGenericTile(data, t2mRGBA, nodataMask, t2mCfg)
	if t2mRGBA[3] != 255 {
		t.Errorf("t2m[-50°C] alpha = %d, want 255 (opaque)", t2mRGBA[3])
	}
	if t2mRGBA[0] != 0xD6 || t2mRGBA[1] != 0x4A || t2mRGBA[2] != 0xD6 {
		t.Errorf("t2m[-50°C] = %v, want clamped -40°C color #D64AD6", t2mRGBA[0:4])
	}
	if t2mRGBA[2*4+3] != 0 {
		t.Errorf("t2m[NaN] alpha = %d, want 0 (transparent)", t2mRGBA[2*4+3])
	}

	windData := []float32{0, 102.0 / 3.6, float32(math.NaN())}
	windRGBA := make([]byte, len(windData)*4)
	renderGenericTile(windData, windRGBA, nodataMask, windCfg)
	if windRGBA[0] != 0xFA || windRGBA[1] != 0xFC || windRGBA[2] != 0xFE || windRGBA[3] != 255 {
		t.Errorf("wind[0 m/s] = %v, want #FAFCFE opaque", windRGBA[0:4])
	}
	if windRGBA[4] != 0xA5 || windRGBA[5] != 0xA5 || windRGBA[6] != 0xFF || windRGBA[7] != 255 {
		t.Errorf("wind[102 km/h] = %v, want #A5A5FF opaque", windRGBA[4:8])
	}
	if windRGBA[2*4+3] != 0 {
		t.Errorf("wind[NaN] alpha = %d, want 0 (transparent)", windRGBA[2*4+3])
	}

	radCfg := BANDS["radar"]
	radData := []float32{0, 20, float32(math.NaN())}
	radRGBA := make([]byte, len(radData)*4)
	renderGenericTile(radData, radRGBA, nodataMask, radCfg)
	if radRGBA[3] != 0 {
		t.Errorf("radar[0 dBZ] alpha = %d, want 0 (transparent dry echo)", radRGBA[3])
	}
	if radRGBA[1*4+3] != 255 {
		t.Errorf("radar[20 dBZ] alpha = %d, want 255", radRGBA[1*4+3])
	}
	if radRGBA[2*4] != 0x9e || radRGBA[2*4+1] != 0x9e || radRGBA[2*4+2] != 0x9e || radRGBA[2*4+3] != 255 {
		t.Errorf("radar[NaN] = %v, want grey #9e9e9e", radRGBA[2*4:3*4])
	}
}

func TestBandAliases(t *testing.T) {
	cases := map[string]string{
		"radar":      "radar",
		"radar_dbz":  "radar",
		"sat_ir11":   "sat_ir11",
		"sat_ch0":    "sat_ir11",
		"t2m":        "t2m",
		"metar_tmpc": "t2m",
		"wind_speed": "wind_speed",
	}
	for in, want := range cases {
		got, cfg, ok := resolveBand(in)
		if !ok || got != want || cfg == nil {
			t.Errorf("resolveBand(%q) = (%q, %v, %v), want %q", in, got, cfg != nil, ok, want)
		}
	}
	if _, _, ok := resolveBand("nonexistent"); ok {
		t.Error("resolveBand should reject unknown band")
	}
}

// TestDbzToMmh spot-checks the Z-R conversion against hand-computed values.
func TestDbzToMmh(t *testing.T) {
	for _, tc := range []struct{ dbz, want float64 }{
		{20, 0.6484}, // (100/200)^(1/1.6)
		{40, 11.532}, // (10^4/200)^(1/1.6)
		{65, 421.07}, // (10^6.5/200)^(1/1.6)
	} {
		if got := dbzToMmh(tc.dbz); abs64(got-tc.want) > 0.01 {
			t.Errorf("dbzToMmh(%v) = %.4f, want ~%.4f", tc.dbz, got, tc.want)
		}
	}
	if dbzToMmh(0) != 0 || dbzToMmh(-5) != 0 {
		t.Error("dbzToMmh should return 0 for dBZ ≤ 0")
	}
}

func abs64(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
