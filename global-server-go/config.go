package main

// ============================================================================
// config.go — Band configuration and server constants (RegionalFlash model)
// ============================================================================

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// BandConfig describes how to render a single forecast band/channel.
//
// RegionalFlash writes one single-band float32 COG per variable per forecast
// step:
//   - forecast_{obs_YYYYMMDDHHMM}_radar.tiff       (dBZ, 0..75)
//   - forecast_{obs_YYYYMMDDHHMM}_sat_ir11.tiff    (IR 11.2µm brightness temp, °C)
//   - forecast_{cerra_YYYYMMDDHHMM}_t2m.tiff       (2m temperature, °C)
//   - forecast_{cerra_YYYYMMDDHHMM}_wind_speed.tiff (10m wind speed, m/s)
type BandConfig struct {
	Name     string  `json:"name"`
	Min      float64 `json:"min"`
	Max      float64 `json:"max"`
	Colormap string  `json:"colormap"` // "radar_rain", "ir_enhanced", "temperature", "wind", "plasma", "viridis", "greyscale"
	Invert   bool    `json:"invert"`
	DType    string  `json:"dtype"`

	FileBand  string `json:"-"` // filename suffix, e.g. "radar" → forecast_{ts}_radar.tiff
	BandIndex int    `json:"-"` // 1-based raster band within the file (1 for single-band RegionalFlash COGs)

	// SplitValue: for two-segment colormaps (ir_enhanced): the data value in
	// physical units separating the warm greys segment and the cold spectral
	// segment (e.g. -20°C for brightness temperature).
	SplitValue float64 `json:"-"`

	// TransparentBelowMin: when true, values clamped to Min (normalized == 0)
	// render fully transparent instead of the first LUT entry. Enabled for
	// radar (dry echoes < 5 dBZ stay transparent) and disabled for continuous
	// fields (sat_ir11, t2m, wind_speed) so extreme cold tops, sub-zero
	// temperatures, or calm winds never punch transparent holes in the map.
	TransparentBelowMin bool `json:"transparent_below_min,omitempty"`

	// NodataColor: hex color ("#RRGGBB" or "#RRGGBBAA") rendered for
	// no-data pixels (NaN / nodata) instead of transparency. Used by
	// radar: grey outside the OPERA radar coverage mask. Empty = transparent
	// (default, all other bands). Override: BAND_<NAME>_NODATA_COLOR.
	NodataColor string `json:"nodata_color,omitempty"`
	nodataRGBA  *[4]byte

	colormap *[256][4]byte // pre-computed 256-entry RGBA LUT
}

// Region bounds for point queries — full RegionalFlash CERRA EPSG:4326 footprint.
var Region = struct {
	West, North, East, South float64
}{
	West:  -58.5,
	North: 75.5,
	East:  74.5,
	South: 20.0,
}

// Default bounds for RegionalFlash [west, south, east, north]
var defaultBounds = [4]float64{-58.5, 20.0, 74.5, 75.5}

// BANDS maps canonical logical band name → config.
//
// All four RegionalFlash variables are stored as single-band float32 COGs
// (nodata = NaN) reprojected from CERRA LCC (5.5 km) to EPSG:4326 (0.05°,
// 1460×880 px). Note the explicit valid-time staggering:
//   - radar & sat_ir11 are valid at t0 + 3k + 2h (OPERA / SatWeave obs times)
//   - t2m & wind_speed are valid at t0 + 3k      (CERRA synoptic times)
var BANDS = map[string]*BandConfig{
	"radar": {
		Name:                "Radar Reflectivity Forecast (dBZ)",
		Min:                 5,
		Max:                 65,
		Colormap:            "radar_rain",
		Invert:              false,
		DType:               "float32",
		FileBand:            "radar",
		BandIndex:           1,
		TransparentBelowMin: true,
		NodataColor:         "#9e9e9e", // grey outside OPERA coverage
	},
	"sat_ir11": {
		Name:                "Satellite IR 11.2µm (°C)",
		Min:                 -98,
		Max:                 54,
		Colormap:            "ir_enhanced",
		Invert:              false, // physical stops ordered cold (-98°C) → warm (+54°C)
		DType:               "float32",
		FileBand:            "sat_ir11",
		BandIndex:           1,
		TransparentBelowMin: false,
	},
	"t2m": {
		Name:                "2m Temperature (°C)",
		Min:                 -40,
		Max:                 50,
		Colormap:            "temperature",
		Invert:              false,
		DType:               "float32",
		FileBand:            "t2m",
		BandIndex:           1,
		TransparentBelowMin: false,
	},
	"wind_speed": {
		Name:                "10m Wind Speed (m/s)",
		Min:                 0,
		Max:                 38.89, // 140 km/h in m/s (matches wind palette 0..140 km/h)
		Colormap:            "wind",
		Invert:              false,
		DType:               "float32",
		FileBand:            "wind_speed",
		BandIndex:           1,
		TransparentBelowMin: false,
	},
}

// bandAliases maps legacy global-model band identifiers to their canonical
// RegionalFlash band names so existing clients keep working during migration
// without polluting /bands or /available with duplicate entries.
var bandAliases = map[string]string{
	"radar_dbz":  "radar",
	"sat_ch0":    "sat_ir11",
	"metar_tmpc": "t2m",
}

// resolveBand resolves either a canonical band name or a legacy alias to its
// canonical name and BandConfig.
func resolveBand(band string) (string, *BandConfig, bool) {
	if cfg, ok := BANDS[band]; ok {
		return band, cfg, true
	}
	if target, ok := bandAliases[band]; ok {
		if cfg, exists := BANDS[target]; exists {
			return target, cfg, true
		}
	}
	return "", nil, false
}

// fileBandToLogical maps a filename band suffix ("sat") to the logical bands
// it provides. Used when scanning the bucket for available timesteps.
var fileBandToLogical = func() map[string][]string {
	m := make(map[string][]string)
	for name, cfg := range BANDS {
		m[cfg.FileBand] = append(m[cfg.FileBand], name)
	}
	for _, v := range m {
		sort.Strings(v)
	}
	return m
}()

// Environment-driven configuration
var (
	BucketBaseURL = envOr("BUCKET_BASE_URL", "gs://inference_result_flashedges_forecast/forecasts")
	Port          = envOr("PORT", "3002")

	// Tile resampling algorithm passed to GDALRasterIOEx ("cubicspline",
	// "bilinear", "cubic", "lanczos", "average", "gauss", "nearest").
	// Cubic B-spline smooths 0.05° pixels cleanly without ringing or tile seams.
	TileResampling = strings.ToLower(strings.TrimSpace(envOr("TILE_RESAMPLING", "cubicspline")))

	// Tile cache
	TileCacheMaxSize = atoiOr(envOr("TILE_CACHE_MAX_SIZE", "2000"), 2000)

	// COG dataset pool (keep GDAL datasets open for reuse)
	COGPoolMaxSize = atoiOr(envOr("COG_POOL_MAX_SIZE", "50"), 50)
)

func init() {
	// Allow per-band overrides via env, e.g. SAT_CH0_MIN / SAT_CH0_MAX (also
	// _COLORMAP / _INVERT). Useful to tune rendering without rebuilding the
	// image.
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
		if v := os.Getenv(envPrefix + "_NODATA_COLOR"); v != "" {
			cfg.NodataColor = v
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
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
// run_time format: "YYYY-MM-DD_HH-MM" → "YYYY-MM-DD" (also works for compact "YYYYMMDD_HHMM").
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
	sort.Strings(names)
	return names
}

// getBandConfig returns the config for a logical band (or legacy alias), or an error.
func getBandConfig(band string) (*BandConfig, error) {
	_, cfg, ok := resolveBand(band)
	if !ok {
		return nil, fmt.Errorf("invalid band: %s", band)
	}
	return cfg, nil
}

func sortStrings(s []string) {
	sort.Strings(s)
}
