package main

// ============================================================================
// palette.go — Colormaps for the global model server
// ============================================================================

import (
	"log"
	"math"
	"strings"
)

// viridisLUT and plasmaLUT are the exact matplotlib colormaps (256 entries).
// Generated from the BIDS/colormap reference data (CC0).
//
// irEnhancedLUT is the satellite enhanced-IR palette (spectral → greys),
// filled in by colormap_data.go's init().
var viridisLUT [256][3]byte
var plasmaLUT [256][3]byte
var irEnhancedLUT [256][3]byte

// PrecomputedColormaps maps band name → 256-entry RGBA LUT.
var PrecomputedColormaps = map[string]*[256][4]byte{}

func init() {
	// Build the radar rain-rate LUT (log rain-rate axis), identical to
	// lightning-server-go's RadarLUT: index i ↔ rate = exp(logMin +
	// i/255·(logMax−logMin)); entries below the first class threshold stay
	// transparent. buildRadarRainRGBA below resamples it over dBZ.
	radarThresholds = make([]float64, len(RAIN_CLASSES))
	for i, rc := range RAIN_CLASSES {
		radarThresholds[i] = rc.Threshold
	}
	for i := 0; i < 256; i++ {
		rate := math.Exp(radarLogMin + (float64(i)/255.0)*(radarLogMax-radarLogMin))
		if rate < RAIN_CLASSES[0].Threshold {
			continue // stays transparent
		}
		idx := searchSortedRight(radarThresholds, rate) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(radarThresholds) {
			idx = len(radarThresholds) - 1
		}
		radarRateLUT[i] = [4]byte{RAIN_CLASSES[idx].RGB[0], RAIN_CLASSES[idx].RGB[1], RAIN_CLASSES[idx].RGB[2], 255}
	}

	// Build colormap LUTs for each band
	for name, cfg := range BANDS {
		var lut [256][4]byte
		switch cfg.Colormap {
		case "viridis":
			lut = buildRGBAFromRGB(&viridisLUT, cfg.Invert)
		case "plasma":
			lut = buildRGBAFromRGB(&plasmaLUT, cfg.Invert)
		case "temperature":
			lut = buildTemperatureLUT(cfg.Min, cfg.Max, cfg.Invert)
		case "wind":
			lut = buildWindLUT(cfg.Min, cfg.Max, cfg.Invert)
		case "ir_enhanced":
			// Satellite IR: two-segment stretch over the spectral→greys palette
			// (see buildIREnhancedLUT).
			lut = buildIREnhancedLUT(cfg.Min, cfg.Max, cfg.SplitValue, cfg.Invert)
		case "radar_rain":
			// Radar reflectivity: the operational rain-rate colorbar from
			// lightning-server-go (palette_radar_35.py), stretched over the
			// band's dBZ range. See buildRadarRainRGBA.
			lut = buildRadarRainRGBA(cfg.Min, cfg.Max, cfg.Invert)
		case "greyscale":
			// Plain greyscale (white → black); Invert flips the direction.
			lut = buildGreyscaleLUT(cfg.Invert)
		default:
			continue
		}
		cfg.colormap = &lut
		PrecomputedColormaps[name] = &lut

		// Parse the optional no-data color (e.g. radar_dbz grey) into RGBA.
		if cfg.NodataColor != "" {
			if rgba, ok := parseHexColor(cfg.NodataColor); ok {
				cfg.nodataRGBA = &rgba
			} else {
				logInvalidNodataColor(name, cfg.NodataColor)
			}
		}
	}
}

func logInvalidNodataColor(band, color string) {
	// Warn without failing the server — the band renders transparent instead.
	log.Printf("warning: band %s: invalid NODATA_COLOR %q (expected #RRGGBB[AA]) — falling back to transparent", band, color)
}

// parseHexColor parses "#RGB", "#RRGGBB" or "#RRGGBBAA" (leading #
// optional) into RGBA bytes. Alpha defaults to 255 (opaque).
func parseHexColor(s string) ([4]byte, bool) {
	out := [4]byte{0, 0, 0, 255}
	s = strings.TrimPrefix(s, "#")

	switch len(s) {
	case 3, 4: // short form, e.g. "abc" / "abcd"
		for i := 0; i < len(s); i++ {
			v, ok := hexNibble(s[i])
			if !ok {
				return out, false
			}
			out[i] = v * 17 // 0xf → 0xff
		}
		if len(s) == 3 {
			out[3] = 255
		}
	case 6, 8: // long form, e.g. "9e9e9e" / "9e9e9e80"
		for i := 0; i < len(s)/2; i++ {
			hi, ok1 := hexNibble(s[i*2])
			lo, ok2 := hexNibble(s[i*2+1])
			if !ok1 || !ok2 {
				return out, false
			}
			out[i] = hi<<4 | lo
		}
		if len(s) == 6 {
			out[3] = 255
		}
	default:
		return out, false
	}
	return out, true
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// buildRGBAFromRGB converts a 256-entry RGB LUT to RGBA (alpha=255),
// optionally reversed.
func buildRGBAFromRGB(src *[256][3]byte, invert bool) [256][4]byte {
	var lut [256][4]byte
	for i := 0; i < 256; i++ {
		idx := i
		if invert {
			idx = 255 - i
		}
		lut[i] = [4]byte{src[idx][0], src[idx][1], src[idx][2], 255}
	}
	return lut
}

// buildGreyscaleLUT returns a white→black greyscale RGBA LUT (index 0 =
// white, index 255 = black); invert=true reverses it to black→white.
func buildGreyscaleLUT(invert bool) [256][4]byte {
	var lut [256][4]byte
	for i := 0; i < 256; i++ {
		v := byte(255 - i)
		if invert {
			v = byte(i)
		}
		lut[i] = [4]byte{v, v, v, 255}
	}
	return lut
}

// colorStop is a single physical-value anchor in a piecewise-linear RGB ramp.
type colorStop struct {
	val float64
	rgb [3]byte
}

// temperatureStopsC defines the 2m-temperature colorbar in °C (-40..+50°C):
// arctic magenta/violet → deep blue → icy cyan at 0°C → mint/green → yellow →
// orange/red → muted dusty rose/grey for extreme heat.
var temperatureStopsC = []colorStop{
	{-40, [3]byte{0xD6, 0x4A, 0xD6}}, // #D64AD6
	{-35, [3]byte{0xBB, 0x2A, 0xC4}}, // #BB2AC4
	{-30, [3]byte{0x9A, 0x1A, 0xB3}}, // #9A1AB3
	{-25, [3]byte{0x49, 0x0F, 0xA5}}, // #490FA5
	{-20, [3]byte{0x13, 0x32, 0xB2}}, // #1332B2
	{-15, [3]byte{0x18, 0x85, 0xD6}}, // #1885D6
	{-10, [3]byte{0x48, 0xBA, 0xF2}}, // #48BAF2
	{-8, [3]byte{0x66, 0xC5, 0xF5}},  // #66C5F5
	{-6, [3]byte{0x7F, 0xCE, 0xF4}},  // #7FCEF4
	{-5, [3]byte{0x8E, 0xD3, 0xF4}},  // #8ED3F4
	{-4, [3]byte{0x9C, 0xD8, 0xF5}},  // #9CD8F5
	{-3, [3]byte{0xAB, 0xDD, 0xF5}},  // #ABDDF5
	{-2, [3]byte{0xBA, 0xE5, 0xF5}},  // #BAE5F5
	{-1, [3]byte{0xCA, 0xED, 0xF5}},  // #CAEDF5
	{0, [3]byte{0xD9, 0xF5, 0xF5}},   // #D9F5F5
	{1, [3]byte{0xBB, 0xEB, 0xDD}},   // #BBEBDD
	{2, [3]byte{0x9C, 0xE0, 0xC6}},   // #9CE0C6
	{3, [3]byte{0x7E, 0xD6, 0xAE}},   // #7ED6AE
	{4, [3]byte{0x65, 0xCB, 0x92}},   // #65CB92
	{5, [3]byte{0x4C, 0xC0, 0x76}},   // #4CC076
	{6, [3]byte{0x33, 0xB5, 0x5A}},   // #33B55A
	{8, [3]byte{0x1E, 0xAE, 0x1E}},   // #1EAE1E
	{10, [3]byte{0x34, 0xB4, 0x00}},  // #34B400
	{12, [3]byte{0x77, 0xC7, 0x00}},  // #77C700
	{14, [3]byte{0xD2, 0xDC, 0x00}},  // #D2DC00
	{18, [3]byte{0xFF, 0xCE, 0x00}},  // #FFCE00
	{21, [3]byte{0xFF, 0xAF, 0x00}},  // #FFAF00
	{24, [3]byte{0xFF, 0x83, 0x00}},  // #FF8300
	{27, [3]byte{0xFF, 0x54, 0x00}},  // #FF5400
	{30, [3]byte{0xE6, 0x34, 0x00}},  // #E63400
	{35, [3]byte{0xB1, 0x6A, 0x6A}},  // #B16A6A
	{40, [3]byte{0x9D, 0x85, 0x85}},  // #9D8585
	{45, [3]byte{0xA6, 0xA6, 0xA6}},  // #A6A6A6
	{50, [3]byte{0x78, 0x78, 0x78}},  // #787878
}

// windStopsKmh defines the 10m wind-speed colorbar in km/h (0..140 km/h):
// near-white calm → sky blue → teal/green → yellow → orange/red → magenta →
// deep violet → stepped storm indigo/periwinkle (≥100 km/h).
// RegionalFlash wind_speed COGs store m/s, so buildWindLUT scales raster values
// by 3.6 before evaluating these stops.
var windStopsKmh = []colorStop{
	{0, [3]byte{0xFA, 0xFC, 0xFE}},   // #FAFCFE
	{1, [3]byte{0xD7, 0xEB, 0xFA}},   // #D7EBFA
	{2, [3]byte{0xBF, 0xE0, 0xF7}},   // #BFE0F7
	{3, [3]byte{0xAA, 0xD5, 0xF4}},   // #AAD5F4
	{4, [3]byte{0x96, 0xCC, 0xF1}},   // #96CCF1
	{5, [3]byte{0x82, 0xC3, 0xEE}},   // #82C3EE
	{6, [3]byte{0x6F, 0xBA, 0xEC}},   // #6FBAEC
	{7, [3]byte{0x5C, 0xB2, 0xE9}},   // #5CB2E9
	{8, [3]byte{0x46, 0xAA, 0xE6}},   // #46AAE6
	{9, [3]byte{0x3F, 0xBE, 0xD0}},   // #3FBED0
	{10, [3]byte{0x39, 0xD0, 0xB8}},  // #39D0B8
	{11, [3]byte{0x45, 0xD4, 0x90}},  // #45D490
	{12, [3]byte{0x52, 0xD6, 0x5F}},  // #52D65F
	{13, [3]byte{0x6F, 0xD8, 0x4C}},  // #6FD84C
	{14, [3]byte{0x87, 0xD9, 0x32}},  // #87D932
	{15, [3]byte{0xA5, 0xDD, 0x2A}},  // #A5DD2A
	{16, [3]byte{0xC0, 0xE1, 0x1F}},  // #C0E11F
	{17, [3]byte{0xD7, 0xEB, 0x1D}},  // #D7EB1D
	{18, [3]byte{0xED, 0xF5, 0x1A}},  // #EDF51A
	{19, [3]byte{0xEF, 0xED, 0x1C}},  // #EFED1C
	{20, [3]byte{0xF1, 0xE5, 0x1E}},  // #F1E51E
	{22, [3]byte{0xF4, 0xD5, 0x21}},  // #F4D521
	{24, [3]byte{0xF7, 0xC5, 0x24}},  // #F7C524
	{26, [3]byte{0xF8, 0xB4, 0x25}},  // #F8B425
	{30, [3]byte{0xFA, 0xA4, 0x27}},  // #FAA427
	{35, [3]byte{0xFB, 0x79, 0x29}},  // #FB7929
	{40, [3]byte{0xFB, 0x4D, 0x2C}},  // #FB4D2C
	{45, [3]byte{0xEB, 0x2D, 0x3C}},  // #EB2D3C
	{50, [3]byte{0xFF, 0x28, 0x6E}},  // #FF286E
	{55, [3]byte{0xFF, 0x32, 0xA0}},  // #FF32A0
	{60, [3]byte{0xEB, 0x3C, 0xDC}},  // #EB3CDC
	{65, [3]byte{0xFC, 0x61, 0xF8}},  // #FC61F8
	{70, [3]byte{0xD8, 0x4B, 0xE0}},  // #D84BE0
	{75, [3]byte{0xB6, 0x3F, 0xCB}},  // #B63FCB
	{80, [3]byte{0x93, 0x34, 0xB5}},  // #9334B5
	{85, [3]byte{0x7A, 0x2C, 0xA6}},  // #7A2CA6
	{90, [3]byte{0x64, 0x26, 0x96}},  // #642696
	{95, [3]byte{0x55, 0x22, 0x88}},  // #552288
	{100, [3]byte{0xA5, 0xA5, 0xFF}}, // #A5A5FF
	{105, [3]byte{0xA5, 0xA5, 0xFF}}, // #A5A5FF
	{110, [3]byte{0x87, 0x87, 0xFF}}, // #8787FF
	{115, [3]byte{0x87, 0x87, 0xFF}}, // #8787FF
	{120, [3]byte{0x69, 0x69, 0xFF}}, // #6969FF
	{125, [3]byte{0x69, 0x69, 0xFF}}, // #6969FF
	{130, [3]byte{0x52, 0x52, 0xE6}}, // #5252E6
	{135, [3]byte{0x52, 0x52, 0xE6}}, // #5252E6
	{140, [3]byte{0x3C, 0x3C, 0xCC}}, // #3C3CCC
}

// buildTemperatureLUT builds a 256-entry opaque RGBA LUT for 2m temperature
// (°C) over [min, max], preserving physical °C stop anchors even if Min/Max
// are overridden via environment variables.
func buildTemperatureLUT(min, max float64, invert bool) [256][4]byte {
	return buildStopsLUT(temperatureStopsC, min, max, 1.0, invert)
}

// buildWindLUT builds a 256-entry opaque RGBA LUT for 10m wind speed (m/s
// rasters) over [min, max] m/s by converting each sample to km/h (×3.6) and
// interpolating windStopsKmh.
func buildWindLUT(min, max float64, invert bool) [256][4]byte {
	return buildStopsLUT(windStopsKmh, min, max, 3.6, invert)
}

// buildStopsLUT resamples a piecewise-linear sequence of physical-unit color
// stops into a 256-entry opaque RGBA LUT over [min, max]. `scale` converts
// raster units into the stop table's units (e.g. 1.0 for °C, 3.6 for m/s→km/h).
func buildStopsLUT(stops []colorStop, min, max, scale float64, invert bool) [256][4]byte {
	if max <= min {
		max = min + 1
	}
	var lut [256][4]byte
	if len(stops) == 0 {
		return lut
	}

	for i := 0; i < 256; i++ {
		t := float64(i) / 255.0
		if invert {
			t = 1.0 - t
		}
		v := (min + t*(max-min)) * scale
		lut[i] = evalColorStops(stops, v)
	}
	return lut
}

func evalColorStops(stops []colorStop, v float64) [4]byte {
	first := stops[0]
	if v <= first.val {
		return [4]byte{first.rgb[0], first.rgb[1], first.rgb[2], 255}
	}
	last := stops[len(stops)-1]
	if v >= last.val {
		return [4]byte{last.rgb[0], last.rgb[1], last.rgb[2], 255}
	}
	for s := 0; s < len(stops)-1; s++ {
		a, z := stops[s], stops[s+1]
		if v >= a.val && v <= z.val {
			span := z.val - a.val
			if span <= 0 {
				return [4]byte{z.rgb[0], z.rgb[1], z.rgb[2], 255}
			}
			f := (v - a.val) / span
			r := float64(a.rgb[0]) + f*(float64(z.rgb[0])-float64(a.rgb[0]))
			g := float64(a.rgb[1]) + f*(float64(z.rgb[1])-float64(a.rgb[1]))
			b := float64(a.rgb[2]) + f*(float64(z.rgb[2])-float64(a.rgb[2]))
			return [4]byte{byte(math.Round(r)), byte(math.Round(g)), byte(math.Round(b)), 255}
		}
	}
	return [4]byte{last.rgb[0], last.rgb[1], last.rgb[2], 255}
}

// Segment lengths inside irEnhancedLUT (spectral = cold end incl. black,
// greys = warm end). The palette's own spectral↔greys transition falls at
// src index ~163.
const (
	irSpectralLen = 163 // src[0..162]:   black → dark red → … → navy
	irGreysLen    = 93  // src[163..255]: light grey → dark grey
)

// buildIREnhancedLUT composes the enhanced-IR palette over a data range in
// two segments, mirroring trollimage's
//
//	spectral.set_range(cold…) + greys.set_range(warm…)
//
// example (https://trollimage.readthedocs.io/en/latest/colormap.html):
//
// When invert == false (scaled counts where high = cold cloud top):
//   - [min, split]  (warm: surfaces, light cloud) → greyscale ramp:
//     darkest grey at min → lightest grey at split
//   - (split, max]  (cold: cloud tops) → spectral ramp:
//     navy at split → red → black at max
//
// When invert == true (brightness temperature in °C/K where low = cold cloud top):
//   - [min, split]  (cold: cloud tops) → spectral ramp:
//     black at min → red → navy at split
//   - (split, max]  (warm: surfaces, light cloud) → greyscale ramp:
//     lightest grey at split → darkest grey at max
//
// In both orientations, `split` is always expressed directly in physical data
// units (e.g. -20°C for sat_ir11).
func buildIREnhancedLUT(min, max, split float64, invert bool) [256][4]byte {
	// sane fallbacks
	if max <= min {
		max = min + 1
	}
	if split <= min || split >= max {
		if invert {
			split = min + 0.4*(max-min)
		} else {
			split = min + 0.6*(max-min)
		}
	}

	var lut [256][4]byte
	for i := 0; i < 256; i++ {
		v := min + float64(i)/255.0*(max-min)
		var srcIdx int
		if invert {
			// Brightness temperature polarity: low/negative = cold, high = warm.
			if v <= split {
				// cold segment → spectral (black at min, navy at split)
				f := (v - min) / (split - min)
				srcIdx = int(math.Round(f * float64(irSpectralLen-1)))
			} else {
				// warm segment → greys (light at split, dark at max)
				f := (v - split) / (max - split)
				srcIdx = irSpectralLen + int(math.Round(f*float64(irGreysLen-1)))
			}
		} else {
			// Count polarity: low = warm, high = cold.
			if v <= split {
				// warm segment → greys (dark at min, light at split)
				f := (v - min) / (split - min)
				srcIdx = 255 - int(math.Round(f*float64(irGreysLen-1)))
			} else {
				// cold segment → spectral (navy at split, black at max)
				f := (v - split) / (max - split)
				srcIdx = irSpectralLen - 1 - int(math.Round(f*float64(irSpectralLen-1)))
			}
		}
		if srcIdx < 0 {
			srcIdx = 0
		}
		if srcIdx > 255 {
			srcIdx = 255
		}
		c := irEnhancedLUT[srcIdx]
		lut[i] = [4]byte{c[0], c[1], c[2], 255}
	}

	return lut
}

// ---------------------------------------------------------------------------
// Radar palette (rain-rate colorbar shared with lightning-server-go)
// ---------------------------------------------------------------------------

// RainClass is one segment of the operational rain-rate palette from
// palette_radar_35.py, as served by lightning-server-go.
type RainClass struct {
	Threshold float64 // lower bound of the segment (mm/h)
	RGB       [3]byte
}

// RAIN_CLASSES — 34 classes from palette_radar_35.py (thresholds 0.02 → 341.9 mm/h).
// Kept byte-identical to lightning-server-go/palette.go so both tile
// servers render the exact same radar colorbar.
var RAIN_CLASSES = []RainClass{
	{0.02, [3]byte{155, 190, 196}},
	{0.04, [3]byte{102, 191, 199}},
	{0.06, [3]byte{126, 225, 240}},
	{0.09, [3]byte{98, 235, 253}},
	{0.12, [3]byte{51, 170, 207}},
	{0.16, [3]byte{19, 155, 228}},
	{0.23, [3]byte{18, 117, 230}},
	{0.32, [3]byte{8, 38, 225}},
	{0.4, [3]byte{2, 254, 1}},
	{0.6, [3]byte{3, 237, 1}},
	{0.9, [3]byte{2, 221, 4}},
	{1.1, [3]byte{1, 207, 0}},
	{1.2, [3]byte{1, 192, 1}},
	{1.6, [3]byte{1, 174, 2}},
	{2.8, [3]byte{1, 160, 0}},
	{3.2, [3]byte{0, 143, 2}},
	{4.4, [3]byte{248, 239, 1}},
	{6.1, [3]byte{239, 208, 0}},
	{8.5, [3]byte{234, 180, 0}},
	{10.0, [3]byte{241, 148, 2}},
	{12.9, [3]byte{253, 114, 2}},
	{18.0, [3]byte{252, 80, 1}},
	{22.3, [3]byte{252, 41, 2}},
	{30.2, [3]byte{251, 1, 1}},
	{39.2, [3]byte{238, 1, 0}},
	{50.1, [3]byte{210, 1, 4}},
	{63.6, [3]byte{196, 0, 0}},
	{80.7, [3]byte{172, 0, 0}},
	{102.5, [3]byte{251, 201, 252}},
	{130.1, [3]byte{229, 162, 230}},
	{166.2, [3]byte{202, 124, 198}},
	{211.4, [3]byte{178, 87, 180}},
	{268.8, [3]byte{151, 45, 152}},
	{341.9, [3]byte{255, 185, 255}},
}

// Radar log-mapping constants (mirrors lightning-server-go/palette.go).
var (
	radarMaxRate    = float64(RAIN_CLASSES[len(RAIN_CLASSES)-1].Threshold)
	radarLogMin     = math.Log(0.005)
	radarLogMax     = math.Log(radarMaxRate)
	radarThresholds []float64
)

// radarRateLUT is a 256-entry RGBA LUT over the log rain-rate axis —
// identical to lightning-server-go's RadarLUT. It is an intermediate:
// buildRadarRainRGBA resamples it over the band's dBZ range.
var radarRateLUT [256][4]byte

// buildRadarRainRGBA stretches the lightning-server rain-rate colorbar over
// the band's dBZ range [min, max]: each LUT index ↔ dBZ → rain rate via the
// Marshall-Palmer Z-R relation → RAIN_CLASSES color (log-mapped). This is
// exactly lightning-server-go's per-pixel renderRadarTile math, evaluated
// once per LUT entry; since log(rain rate) is affine in dBZ under the Z-R
// relation, the log stretch is preserved by the linear dBZ resampling.
//
// Entries whose rate falls below the first class threshold get the first
// class color (the generic renderer forces alpha=255, so a transparent LUT
// entry would render black); with the default Min=5 dBZ every in-range
// value maps above the first threshold anyway.
func buildRadarRainRGBA(min, max float64, invert bool) [256][4]byte {
	if max <= min {
		max = min + 1
	}

	first := RAIN_CLASSES[0].RGB
	var lut [256][4]byte
	for i := 0; i < 256; i++ {
		dbz := min + float64(i)/255.0*(max-min)
		c := radarRateLUT[radarRateIndex(dbzToMmh(dbz))]
		if c[3] == 0 {
			c = [4]byte{first[0], first[1], first[2], 255}
		}
		lut[i] = c
	}

	if invert {
		for i, j := 0, 255; i < j; i, j = i+1, j-1 {
			lut[i], lut[j] = lut[j], lut[i]
		}
	}
	return lut
}

// radarRateIndex maps a rain rate (mm/h) to a radarRateLUT index, using the
// same clamps and log normalization as lightning-server-go's renderer.
func radarRateIndex(rate float64) int {
	if rate < 0.01 {
		rate = 0.01
	}
	if rate > radarMaxRate {
		rate = radarMaxRate
	}
	norm := (math.Log(rate) - radarLogMin) / (radarLogMax - radarLogMin)
	if norm < 0 {
		norm = 0
	}
	if norm > 1 {
		norm = 1
	}
	idx := int(norm * 255)
	if idx < 1 {
		idx = 0
	}
	return idx
}

// searchSortedRight returns the index where `value` would be inserted to keep
// the slice sorted (right side), matching numpy.searchsorted(side='right').
func searchSortedRight(sorted []float64, value float64) int {
	lo, hi := 0, len(sorted)
	for lo < hi {
		mid := (lo + hi) / 2
		if value >= sorted[mid] {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// dbzToMmh converts radar reflectivity (dBZ) to rain rate (mm/h) via the
// Marshall-Palmer Z-R relationship: Z = 200·R^1.6 → R = (Z/200)^(1/1.6).
func dbzToMmh(dbz float64) float64 {
	if dbz <= 0 {
		return 0
	}
	z := math.Pow(10.0, dbz/10.0)
	return math.Pow(z/200.0, 1.0/1.6)
}
