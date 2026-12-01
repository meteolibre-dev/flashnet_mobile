package main

// ============================================================================
// palette.go — Colormaps for the global model server
// ============================================================================

import (
	"log"
	"math"
	"strings"
)

// viridisLUT and plasmaLUT are the exact matplotlib colormaps (256 entries),
// generated from the BIDS/colormap reference data (CC0) in colormap_data.go.
var viridisLUT [256][3]byte
var plasmaLUT [256][3]byte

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
			// Satellite IR brightness temperature (°C): physical-stop enhanced-IR
			// palette (-98..+54°C, cold spectral cloud tops ≤ -15°C → warm greyscale).
			lut = buildIREnhancedLUT(cfg.Min, cfg.Max, cfg.Invert)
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

// satIRStopsC defines the enhanced Satellite IR brightness-temperature palette
// in °C (-98.5..+52.5°C, Meteologix IR simulation scale):
//   - ≤ -90°C: dark grey → white (extreme overshooting tops)
//   - -89..-70°C: pale lavender → magenta → deep purple
//   - -69..-58°C: dark brown → rust → bright orange
//   - -57..-49°C: orange → gold → vivid yellow
//   - -48..-31°C: chartreuse → vivid green → teal
//   - -30..-15°C: cobalt blue → sky blue → bright/ice cyan
//   - ≥ -14.5°C: pure white → smooth greyscale → near-black (+52.5°C)
var satIRStopsC = []colorStop{
	{-98.5, [3]byte{0x72, 0x6D, 0x6C}}, // #726D6C
	{-97.5, [3]byte{0x87, 0x83, 0x82}}, // #878382
	{-96.5, [3]byte{0x98, 0x94, 0x92}}, // #989492
	{-95.5, [3]byte{0xA2, 0x9E, 0x9C}}, // #A29E9C
	{-94.5, [3]byte{0xAC, 0xA8, 0xA6}}, // #ACA8A6
	{-93.5, [3]byte{0xB7, 0xB4, 0xB2}}, // #B7B4B2
	{-92.5, [3]byte{0xCD, 0xCB, 0xCB}}, // #CDCBCB
	{-91.5, [3]byte{0xDA, 0xDA, 0xD9}}, // #DADAD9
	{-90.5, [3]byte{0xE1, 0xE1, 0xE1}}, // #E1E1E1
	{-89.5, [3]byte{0xF6, 0xF3, 0xF7}}, // #F6F3F7
	{-88.5, [3]byte{0xEC, 0xEA, 0xEC}}, // #ECEAEC
	{-87.5, [3]byte{0xF0, 0xEA, 0xF2}}, // #F0EAF2
	{-86.5, [3]byte{0xE6, 0xD9, 0xE9}}, // #E6D9E9
	{-85.5, [3]byte{0xDC, 0xC2, 0xE0}}, // #DCC2E0
	{-84.5, [3]byte{0xD9, 0xBA, 0xDF}}, // #D9BADF
	{-83.5, [3]byte{0xCA, 0xAA, 0xD0}}, // #CAAAD0
	{-82.5, [3]byte{0xBD, 0x93, 0xC5}}, // #BD93C5
	{-81.5, [3]byte{0xB9, 0x89, 0xBF}}, // #B989BF
	{-80.5, [3]byte{0xB0, 0x79, 0xB8}}, // #B079B8
	{-79.5, [3]byte{0xA4, 0x62, 0xAC}}, // #A462AC
	{-78.5, [3]byte{0x9D, 0x58, 0xA7}}, // #9D58A7
	{-77.5, [3]byte{0x95, 0x4B, 0x9E}}, // #954B9E
	{-76.5, [3]byte{0x92, 0x3F, 0x99}}, // #923F99
	{-75.5, [3]byte{0x89, 0x37, 0x8D}}, // #89378D
	{-74.5, [3]byte{0x78, 0x26, 0x76}}, // #782676
	{-73.5, [3]byte{0x6F, 0x1E, 0x6A}}, // #6F1E6A
	{-72.5, [3]byte{0x67, 0x17, 0x5E}}, // #67175E
	{-71.5, [3]byte{0x5E, 0x0F, 0x53}}, // #5E0F53
	{-70.5, [3]byte{0x56, 0x0C, 0x47}}, // #560C47
	{-69.5, [3]byte{0x58, 0x35, 0x27}}, // #583527
	{-68.5, [3]byte{0x6D, 0x3C, 0x25}}, // #6D3C25
	{-67.5, [3]byte{0x72, 0x3E, 0x25}}, // #723E25
	{-66.5, [3]byte{0x82, 0x44, 0x2C}}, // #82442C
	{-65.5, [3]byte{0x99, 0x4B, 0x2B}}, // #994B2B
	{-64.5, [3]byte{0xA0, 0x50, 0x2B}}, // #A0502B
	{-63.5, [3]byte{0xAB, 0x55, 0x2D}}, // #AB552D
	{-62.5, [3]byte{0xC1, 0x5F, 0x2E}}, // #C15F2E
	{-61.5, [3]byte{0xCA, 0x5D, 0x37}}, // #CA5D37
	{-60.5, [3]byte{0xD5, 0x63, 0x36}}, // #D56336
	{-59.5, [3]byte{0xE9, 0x6B, 0x39}}, // #E96B39
	{-58.5, [3]byte{0xED, 0x6F, 0x37}}, // #ED6F37
	{-57.5, [3]byte{0xED, 0x7C, 0x3A}}, // #ED7C3A
	{-56.5, [3]byte{0xE8, 0x92, 0x3E}}, // #E8923E
	{-55.5, [3]byte{0xE8, 0x9F, 0x40}}, // #E89F40
	{-54.5, [3]byte{0xE7, 0xB3, 0x44}}, // #E7B344
	{-53.5, [3]byte{0xE9, 0xBE, 0x49}}, // #E9BE49
	{-52.5, [3]byte{0xE8, 0xD9, 0x51}}, // #E8D951
	{-51.5, [3]byte{0xE3, 0xE2, 0x52}}, // #E3E252
	{-50.5, [3]byte{0xE3, 0xF0, 0x55}}, // #E3F055
	{-49.5, [3]byte{0xE7, 0xFC, 0x57}}, // #E7FC57
	{-48.5, [3]byte{0xDF, 0xFD, 0x57}}, // #DFFD57
	{-47.5, [3]byte{0xD6, 0xFE, 0x57}}, // #D6FE57
	{-46.5, [3]byte{0xCC, 0xFC, 0x56}}, // #CCFC56
	{-45.5, [3]byte{0xBF, 0xFD, 0x56}}, // #BFFD56
	{-44.5, [3]byte{0xB1, 0xFB, 0x55}}, // #B1FB55
	{-43.5, [3]byte{0xA5, 0xF8, 0x54}}, // #A5F854
	{-42.5, [3]byte{0xA2, 0xF8, 0x54}}, // #A2F854
	{-41.5, [3]byte{0x98, 0xF8, 0x54}}, // #98F854
	{-40.5, [3]byte{0x8D, 0xF6, 0x53}}, // #8DF653
	{-39.5, [3]byte{0x84, 0xE9, 0x50}}, // #84E950
	{-38.5, [3]byte{0x7D, 0xDA, 0x54}}, // #7DDA54
	{-37.5, [3]byte{0x70, 0xC5, 0x57}}, // #70C557
	{-36.5, [3]byte{0x69, 0xB7, 0x5E}}, // #69B75E
	{-35.5, [3]byte{0x5B, 0xA5, 0x6B}}, // #5BA56B
	{-34.5, [3]byte{0x56, 0x9A, 0x73}}, // #569A73
	{-33.5, [3]byte{0x53, 0x8C, 0x78}}, // #538C78
	{-32.5, [3]byte{0x49, 0x7F, 0x7F}}, // #497F7F
	{-31.5, [3]byte{0x40, 0x72, 0x8B}}, // #40728B
	{-30.5, [3]byte{0x39, 0x5C, 0x99}}, // #395C99
	{-29.5, [3]byte{0x2C, 0x45, 0xA5}}, // #2C45A5
	{-28.5, [3]byte{0x2D, 0x54, 0xAF}}, // #2D54AF
	{-27.5, [3]byte{0x37, 0x64, 0xA3}}, // #3764A3
	{-26.5, [3]byte{0x3A, 0x69, 0xB9}}, // #3A69B9
	{-25.5, [3]byte{0x3E, 0x7A, 0xB5}}, // #3E7AB5
	{-24.5, [3]byte{0x44, 0x86, 0xC0}}, // #4486C0
	{-23.5, [3]byte{0x49, 0x92, 0xC6}}, // #4992C6
	{-22.5, [3]byte{0x4F, 0x9E, 0xCE}}, // #4F9ECE
	{-21.5, [3]byte{0x57, 0xAE, 0xDC}}, // #57AEDC
	{-20.5, [3]byte{0x61, 0xC3, 0xD9}}, // #61C3D9
	{-19.5, [3]byte{0x6E, 0xDE, 0xEA}}, // #6EDEEA
	{-18.5, [3]byte{0x73, 0xE8, 0xEF}}, // #73E8EF
	{-17.5, [3]byte{0x7A, 0xFC, 0xFA}}, // #7AFCFA
	{-16.5, [3]byte{0xA2, 0xFC, 0xFC}}, // #A2FCFC
	{-15.5, [3]byte{0xCD, 0xFC, 0xFE}}, // #CDFCFE
	{-14.5, [3]byte{0xFE, 0xFE, 0xFE}}, // #FEFEFE
	{-13.5, [3]byte{0xFB, 0xFB, 0xFB}}, // #FBFBFB
	{-12.5, [3]byte{0xF5, 0xF5, 0xF5}}, // #F5F5F5
	{-11.5, [3]byte{0xF2, 0xF2, 0xF2}}, // #F2F2F2
	{-10.5, [3]byte{0xEC, 0xEC, 0xEC}}, // #ECECEC
	{-9.5, [3]byte{0xE9, 0xE9, 0xE9}},  // #E9E9E9
	{-8.5, [3]byte{0xE3, 0xE3, 0xE3}},  // #E3E3E3
	{-7.5, [3]byte{0xDD, 0xDD, 0xDD}},  // #DDDDDD
	{-6.5, [3]byte{0xD7, 0xD7, 0xD7}},  // #D7D7D7
	{-5.5, [3]byte{0xD1, 0xD1, 0xD1}},  // #D1D1D1
	{-4.5, [3]byte{0xCB, 0xCB, 0xCB}},  // #CBCBCB
	{-3.5, [3]byte{0xC5, 0xC5, 0xC5}},  // #C5C5C5
	{-2.5, [3]byte{0xC2, 0xC2, 0xC2}},  // #C2C2C2
	{-1.5, [3]byte{0xBC, 0xBC, 0xBC}},  // #BCBCBC
	{-0.5, [3]byte{0xB9, 0xB9, 0xB9}},  // #B9B9B9
	{1, [3]byte{0xB0, 0xB0, 0xB0}},     // #B0B0B0
	{3, [3]byte{0xA7, 0xA7, 0xA7}},     // #A7A7A7
	{5, [3]byte{0xA1, 0xA1, 0xA1}},     // #A1A1A1
	{7, [3]byte{0x9B, 0x9B, 0x9B}},     // #9B9B9B
	{9.25, [3]byte{0x95, 0x95, 0x95}},  // #959595
	{11.75, [3]byte{0x8C, 0x8C, 0x8C}}, // #8C8C8C
	{14.25, [3]byte{0x83, 0x83, 0x83}}, // #838383
	{16.75, [3]byte{0x7A, 0x7A, 0x7A}}, // #7A7A7A
	{19.5, [3]byte{0x71, 0x71, 0x71}},  // #717171
	{22.5, [3]byte{0x68, 0x68, 0x68}},  // #686868
	{25.5, [3]byte{0x5F, 0x5F, 0x5F}},  // #5F5F5F
	{28.5, [3]byte{0x56, 0x56, 0x56}},  // #565656
	{31.5, [3]byte{0x4D, 0x4D, 0x4D}},  // #4D4D4D
	{34.5, [3]byte{0x44, 0x44, 0x44}},  // #444444
	{37.5, [3]byte{0x3B, 0x3B, 0x3B}},  // #3B3B3B
	{40.5, [3]byte{0x32, 0x32, 0x32}},  // #323232
	{43.5, [3]byte{0x29, 0x29, 0x29}},  // #292929
	{46.5, [3]byte{0x20, 0x20, 0x20}},  // #202020
	{49.5, [3]byte{0x17, 0x17, 0x17}},  // #171717
	{52.5, [3]byte{0x11, 0x11, 0x11}},  // #111111
}

// buildIREnhancedLUT builds a 256-entry opaque RGBA LUT for satellite IR
// brightness temperature (°C) over [min, max], preserving physical °C anchors.
func buildIREnhancedLUT(min, max float64, invert bool) [256][4]byte {
	return buildStopsLUT(satIRStopsC, min, max, 1.0, invert)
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
