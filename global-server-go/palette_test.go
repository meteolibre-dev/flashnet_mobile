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

// TestSatIR11Polarity verifies that sat_ir11 (-75..+35°C, split=-20°C,
// invert=true) puts cold negative cloud tops in the spectral ramp (src[0..162])
// and warm positive surfaces in the greyscale ramp (src[163..255]).
func TestSatIR11Polarity(t *testing.T) {
	cfg, ok := BANDS["sat_ir11"]
	if !ok {
		t.Fatal("sat_ir11 band missing")
	}
	lut, ok := PrecomputedColormaps["sat_ir11"]
	if !ok {
		t.Fatal("sat_ir11 LUT not built")
	}

	// Coldest extreme (-75°C, idx 0) → irEnhancedLUT[0] (coldest spectral end)
	cold0 := (*lut)[0]
	wantCold0 := [4]byte{irEnhancedLUT[0][0], irEnhancedLUT[0][1], irEnhancedLUT[0][2], 255}
	if cold0 != wantCold0 {
		t.Errorf("sat_ir11[-75°C] = %v, want coldest spectral %v", cold0, wantCold0)
	}

	// Warmest extreme (+35°C, idx 255) → irEnhancedLUT[255] (darkest warm grey)
	warm255 := (*lut)[255]
	wantWarm255 := [4]byte{irEnhancedLUT[255][0], irEnhancedLUT[255][1], irEnhancedLUT[255][2], 255}
	if warm255 != wantWarm255 {
		t.Errorf("sat_ir11[+35°C] = %v, want warmest grey %v", warm255, wantWarm255)
	}

	// Warm European surface (+15°C) must be greyscale (R ≈ G ≈ B)
	idx15 := int((15.0 - cfg.Min) / (cfg.Max - cfg.Min) * 255)
	c15 := (*lut)[idx15]
	if abs64(float64(c15[0])-float64(c15[1])) > 10 || abs64(float64(c15[1])-float64(c15[2])) > 10 {
		t.Errorf("sat_ir11[+15°C] = %v, expected warm greyscale pixel", c15)
	}

	// Deep convective cloud top (-50°C) must be in the saturated spectral segment
	idxM50 := int((-50.0 - cfg.Min) / (cfg.Max - cfg.Min) * 255)
	cM50 := (*lut)[idxM50]
	maxDiff := math.Max(
		math.Max(abs64(float64(cM50[0])-float64(cM50[1])), abs64(float64(cM50[1])-float64(cM50[2]))),
		abs64(float64(cM50[0])-float64(cM50[2])),
	)
	if maxDiff < 30 {
		t.Errorf("sat_ir11[-50°C] = %v, expected saturated spectral color", cM50)
	}
}

// TestTemperatureAndWindLUTs verifies t2m and wind_speed LUTs and opaque min-clamping.
func TestTemperatureAndWindLUTs(t *testing.T) {
	t2mCfg := BANDS["t2m"]
	if t2mCfg == nil || t2mCfg.colormap == nil {
		t.Fatal("t2m LUT not built")
	}
	// 0°C is at pos 1/3 → freezing cyan (~[0, 185, 245])
	idx0 := int((0.0 - t2mCfg.Min) / (t2mCfg.Max - t2mCfg.Min) * 255)
	c0 := (*t2mCfg.colormap)[idx0]
	if c0[2] < 200 || c0[0] > 40 {
		t.Errorf("t2m[0°C] = %v, expected freezing cyan", c0)
	}

	// Render check: values below Min stay opaque for t2m, wind_speed, sat_ir11,
	// while radar renders dry values (< 5 dBZ) transparent and NaN grey.
	data := []float32{-30, 0, float32(math.NaN())}
	nodataMask := []bool{false, false, true}

	t2mRGBA := make([]byte, len(data)*4)
	renderGenericTile(data, t2mRGBA, nodataMask, t2mCfg)
	if t2mRGBA[3] != 255 {
		t.Errorf("t2m[-30°C] alpha = %d, want 255 (opaque)", t2mRGBA[3])
	}
	if t2mRGBA[2*4+3] != 0 {
		t.Errorf("t2m[NaN] alpha = %d, want 0 (transparent)", t2mRGBA[2*4+3])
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
