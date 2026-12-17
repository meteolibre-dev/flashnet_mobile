package main

// ============================================================================
// config.go — Band configuration and server constants
// ============================================================================

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// BandConfig describes how to render a single forecast band/channel.
type BandConfig struct {
	Name     string  `json:"name"`
	Min      float64 `json:"min"`
	Max      float64 `json:"max"`
	Colormap string  `json:"colormap"`  // "custom" for lightning, "viridis", "plasma", "greyscale", "ir_enhanced", etc.
	Invert   bool    `json:"invert"`
	DType    string  `json:"dtype"`

	// SplitValue: for two-segment colormaps (ir_enhanced): the data value
	// separating the warm (greyscale) and cold (spectral) segments.
	SplitValue float64 `json:"-"`

	colormap *[256][4]byte // pre-computed 256-entry RGBA LUT (nil for custom/radar)
}

// Region bounds for point queries (covers both v1 and expanded v2 Europe domain)
var Region = struct {
	West, North, East, South float64
}{
	West:  -15.0,
	North: 67.84,
	East:  36.2,
	South: 32.0,
}

// Default bounds for Europe (matches flashnet_v2 native EPSG:4326 grid)
var defaultBounds = [4]float64{-15.0, 32.0, 36.2, 67.84}

// BANDS maps band name → config. Matches the Python BANDS dict exactly.
var BANDS = map[string]*BandConfig{
	"lightning": {
		Name:     "Lightning",
		Min:      0,
		Max:      4,
		Colormap: "custom",
		Invert:   false,
	},
	"sat_ch0": {
		Name:     "Satellite Channel 0 (VIS)",
		Min:      0,
		Max:      12,
		// Same colorbar as global-server-go's VIS channel: greyscale with
		// high reflectance (bright clouds) rendered white (Invert flips the
		// white→black base LUT).
		Colormap: "greyscale",
		Invert:   true, // high reflectance (bright clouds) → white
	},
	"sat_ch1": {
		Name: "Satellite Channel 1 (IR)",
		Min:  3,
		Max:  120,
		// Enhanced-IR colorbar with two-segment stretch (warm greyscale → cold
		// convective ramp, see buildIREnhancedLUT). Unlike the global model's
		// GMGSI counts (high = cold cloud top), this channel is brightness-
		// temperature-like (low = cold cloud top, high = warm surface), so
		// Invert=true flips the palette: cold tops on the convective ramp
		// (cyan-blue → green → yellow → orange → red → dark red → black →
		// grey → white → pink at the coldest overshooting cores), warm
		// surfaces/light cloud on the greyscale ramp.
		Colormap: "ir_enhanced",
		Invert:   true, // regional IR: low value = cold — mirror the palette
		// With Invert=true the effective greys↔convective boundary lands at
		// min+max−split = 46, i.e. the cold convective segment covers the
		// lowest ~37% of the range. Tune with BAND_SAT_CH1_SPLIT if needed.
		SplitValue: 77, // convective (cold tops) ≤ 46 ≤ greys (after inversion)
	},
	"sat_ch2": {
		Name:     "Satellite Channel 2",
		Min:      -3,
		Max:      120,
		Colormap: "plasma",
		Invert:   true,
	},
	"radar": {
		Name:     "Rain Rate (mm/h)",
		Min:      0,
		Max:      130,
		Colormap: "custom", // Uses palette_radar_35 with log mapping
		Invert:   false,
	},
}

// LightningColorEntries is the lightning colormap as an ORDERED slice.
// Must be a slice (not a map) so iteration is deterministic — Go maps
// iterate in random order, which would let a lower-valued entry overwrite
// a higher one and produce wrong colors (e.g. green from alpha-blending).
// Entries are sorted ascending; the highest matching entry wins.
var LightningColorEntries = []struct {
	Val   int
	Color [4]byte
}{
	{0, [4]byte{255, 255, 0, 150}}, // Yellow (default for non-zero)
	{1, [4]byte{255, 255, 0, 180}}, // Yellow
	{2, [4]byte{255, 200, 0, 210}}, // Orange-yellow
	{3, [4]byte{255, 100, 0, 230}}, // Orange
	{4, [4]byte{255, 0, 0, 255}},   // Red
}

// LightningDefaultColor is the fallback for non-zero pixels that don't
// match any threshold (shouldn't normally happen).
var LightningDefaultColor = [4]byte{255, 255, 0, 150}

// Environment-driven configuration
var (
	BucketBaseURL = envOr("BUCKET_BASE_URL", "gs://inference_result_meteolibre_forecast/forecasts_v2")
	Port          = envOr("PORT", "3001")

	// Observed-radar (OPERA) source — see obs.go. Same bucket as forecasts.
	ObsPrefix          = envOr("OBS_PREFIX", "observations")
	ObsRefreshInterval = time.Duration(atoiOr(envOr("OBS_REFRESH_SECONDS", "60"), 60)) * time.Second

	// Forecast file schema ("v1" uses sat_ch0/sat_ch1, "v2" uses vis06/ir105).
	// Empty = auto-detect from BucketBaseURL prefix ("v2" if prefix contains "v2").
	ForecastSchema = strings.ToLower(strings.TrimSpace(os.Getenv("FORECAST_SCHEMA")))

	// Minimum signal cutoffs to suppress near-zero diffusion background noise
	// in flashnet_v2 (where dry radar/lightning pixels are clipped at 0 rather
	// than masked to NaN). Override via RADAR_MIN_DBZ / LIGHTNING_MIN_VAL.
	RadarMinDBZ     = parseFloatOr(os.Getenv("RADAR_MIN_DBZ"), 0.5)
	LightningMinVal = parseFloatOr(os.Getenv("LIGHTNING_MIN_VAL"), 0.05)

	// Tile resampling algorithm passed to GDALRasterIOEx ("cubicspline",
	// "bilinear", "cubic", "lanczos", "average", "gauss", "nearest").
	// Cubic B-spline smooths 2 km pixels cleanly without ringing or tile seams.
	TileResampling = strings.ToLower(strings.TrimSpace(envOr("TILE_RESAMPLING", "cubicspline")))

	// Tile cache
	TileCacheMaxSize = atoiOr(envOr("TILE_CACHE_MAX_SIZE", "2000"), 2000)

	// COG dataset pool (keep GDAL datasets open for reuse; 200 fits a full 6h v2 run + obs)
	COGPoolMaxSize = atoiOr(envOr("COG_POOL_MAX_SIZE", "200"), 200)
)

func init() {
	// Allow per-band overrides via env, e.g. BAND_SAT_CH1_MIN /
	// BAND_SAT_CH1_MAX (also _COLORMAP / _INVERT / _SPLIT — the latter for
	// the two-segment ir_enhanced colormap). Useful to tune rendering
	// without rebuilding the image. Must run before palette.go's init()
	// builds the LUTs (files initialize alphabetically: config < palette).
	for name, cfg := range BANDS {
		envPrefix := "BAND_" + strings.ToUpper(name)
		if v := os.Getenv(envPrefix + "_MIN"); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				cfg.Min = f
			}
		}
		if v := os.Getenv(envPrefix + "_MAX"); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				cfg.Max = f
			}
		}
		if v := os.Getenv(envPrefix + "_SPLIT"); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				cfg.SplitValue = f
			}
		}
		if v := os.Getenv(envPrefix + "_COLORMAP"); v != "" {
			cfg.Colormap = v
		}
		if v := os.Getenv(envPrefix + "_INVERT"); v != "" {
			b, err := strconv.ParseBool(v)
			cfg.Invert = err == nil && b
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseFloatOr(s string, fallback float64) float64 {
	if s == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return fallback
	}
	return f
}

// bandAliases maps v2 GCS/API band names onto the canonical v1 BANDS keys so
// existing mobile/web clients (using sat_ch0/sat_ch1) and newer clients (using
// vis06/ir105) both work seamlessly.
var bandAliases = map[string]string{
	"vis06": "sat_ch0",
	"ir105": "sat_ch1",
}

// v2FileBands maps canonical BANDS keys to flashnet_v2 COG filename suffixes.
var v2FileBands = map[string]string{
	"sat_ch0": "vis06",
	"sat_ch1": "ir105",
}

// canonicalBand normalizes an API or GCS band name to its canonical BANDS key.
func canonicalBand(band string) string {
	if mapped, ok := bandAliases[band]; ok {
		return mapped
	}
	return band
}

// effectiveForecastSchema returns "v2" or "v1" based on FORECAST_SCHEMA or
// auto-detection from the configured forecast prefix.
func effectiveForecastSchema() string {
	if ForecastSchema == "v1" || ForecastSchema == "v2" {
		return ForecastSchema
	}
	if strings.Contains(strings.ToLower(getForecastPrefix()), "v2") {
		return "v2"
	}
	return "v1"
}

// gcsBandName returns the filename suffix used on GCS for the given band.
func gcsBandName(band string) string {
	canon := canonicalBand(band)
	if effectiveForecastSchema() == "v2" {
		if v2Name, ok := v2FileBands[canon]; ok {
			return v2Name
		}
	}
	return canon
}

func atoiOr(s string, fallback int) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return fallback
	}
	return n
}

// extractRunDate extracts the date portion from a run_time string.
// run_time format: "YYYY-MM-DD_HH-MM_region" → "YYYY-MM-DD"
func extractRunDate(runTime string) string {
	for i, c := range runTime {
		if c == '_' {
			return runTime[:i]
		}
	}
	return runTime
}

func bandNames() []string {
	names := make([]string, 0, len(BANDS))
	for name := range BANDS {
		names = append(names, name)
	}
	return names
}
