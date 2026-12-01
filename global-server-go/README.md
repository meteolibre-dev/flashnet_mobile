# global-server-go

High-performance COG tile server for the **RegionalFlash** pan-European weather
model (0.05° / 3h, 24h rollout), based on [lightning-server-go](../lightning-server-go).

## RegionalFlash layout & bands

| | lightning-server-go (local model) | global-server-go (RegionalFlash) |
|---|---|---|
| **Model** | Local 1 km / 10 min | RegionalFlash Europe 0.05° / 3 h |
| **Bucket** | `gs://inference_result_meteolibre_forecast` | `gs://inference_result_flashedges_forecast` |
| **Layout** | `forecasts/YYYY-MM-DD/{run}/forecast_{ts}_{band}.tiff` | `forecasts/YYYY-MM-DD/YYYY-MM-DD_HH-MM/forecast_{ts}_{band}.tiff` + `forecasts/latest.json` |
| **Bands** | lightning, radar, sat_ch0–2 | `radar` (dBZ), `sat_ir11` (IR 11.2µm °C), `t2m` (2m temp °C), `wind_speed` (10m wind m/s) — single-band `float32` COGs |
| **Bounds** | Europe (-10, 33, 33, 65) | Full CERRA (-58.5, 20.0, 74.5, 75.5) |
| **Raster size** | ~4000×4000 | 2660×1110 |

### Bands & colormaps

- **`radar`** (`forecast_{obs_ts}_radar.tiff`, valid at `t0 + 3k + 2h`): OPERA
  radar reflectivity in `dBZ` (`5..65 dBZ`), rendered with the operational
  `radar_rain` colorbar (`palette_radar_35.py` via Marshall-Palmer Z-R). Dry
  echoes `< 5 dBZ` render transparent (`transparent_below_min: true`); pixels
  outside OPERA coverage (`NaN`) render grey (`#9e9e9e`, override with
  `BAND_RADAR_NODATA_COLOR`).
- **`sat_ir11`** (`forecast_{obs_ts}_sat_ir11.tiff`, valid at `t0 + 3k + 2h`):
  SatWeave IR 11.2µm brightness temperature in `°C` (`-75..+35°C`), rendered
  with the two-segment `ir_enhanced` palette (`Invert=true`, cold cloud tops
  `≤ -20°C` on the spectral ramp, warm surfaces/low clouds `> -20°C` on the
  greyscale ramp; tune split with `BAND_SAT_IR11_SPLIT`).
- **`t2m`** (`forecast_{cerra_ts}_t2m.tiff`, valid at `t0 + 3k`): 2m
  temperature in `°C` (`-40..+50°C`), rendered with the `temperature`
  meteorological palette (magenta/violet → deep blue → icy cyan at `0°C` →
  mint/green → yellow → orange/red → dusty grey above `35°C`).
- **`wind_speed`** (`forecast_{cerra_ts}_wind_speed.tiff`, valid at `t0 + 3k`):
  10m wind speed in `m/s` (`0..38.89 m/s`, i.e. `0..140 km/h`), rendered with
  the `wind` palette (km/h color stops evaluated after `×3.6` conversion:
  near-white → sky blue → teal/green → yellow → orange/red → magenta → violet →
  stepped storm indigo `≥ 100 km/h`).

Legacy global-model aliases (`radar_dbz → radar`, `sat_ch0 → sat_ir11`,
`metar_tmpc → t2m`) are also accepted on tile/info/point/preview endpoints for
backward compatibility.

Because RegionalFlash timestamps each variable with its exact UTC valid time
(`t0 + 3k` for `t2m`/`wind_speed`, `t0 + 3k + 2h` for `radar`/`sat_ir11`),
`/available` returns all 16 timestamps with per-timestamp `available_bands`,
and supports `?band=<name>` filtering to return only timestamps valid for a
specific variable.

## Anonymous fallback

If no GCS credentials are configured (`GCP_CREDENTIALS_B64`, `GCP_CREDENTIALS`
or the metadata server), the server automatically:
- reads rasters over `/vsicurl/https://storage.googleapis.com/...` (GDAL)
- lists the bucket unauthenticated (Go API client)

This works because the bucket objects are publicly readable — handy for local
dev. On Cloud Run, Workload Identity/metadata server credentials are used and
rasters are read via authenticated `/vsigs/`.

## Build & Run

```bash
cd global-server-go
go build -o global-server-go .
GCS_ANONYMOUS=1 ./global-server-go   # local, public bucket
# or
docker compose up -d                 # binds to localhost:3002
```

Requires Go 1.22+ and `libgdal-dev` (cgo).

## Configuration

| Variable | Default | Description |
|---|---|---|
| `PORT` | `3002` (Docker: `8080`) | Server listen port |
| `BUCKET_BASE_URL` | `gs://inference_result_flashedges_forecast/forecasts` | GCS bucket URL |
| `TILE_CACHE_MAX_SIZE` | `2000` | Max LRU tile cache entries |
| `COG_POOL_MAX_SIZE` | `50` | Max open GDAL datasets |
| `GDAL_CACHEMAX` | `500` | GDAL internal cache (MB) |
| `BAND_SAT_IR11_MIN/MAX` | `-75` / `35` | IR 11.2µm (°C, low = cold) render range override |
| `BAND_SAT_IR11_SPLIT` | `-20` | IR cold-spectral ↔ warm-greys boundary (°C) |
| `BAND_T2M_MIN/MAX` | `-40` / `50` | 2m temperature (°C) render range override |
| `BAND_WIND_SPEED_MIN/MAX` | `0` / `38.89` | 10m wind speed (m/s, 0..140 km/h) render range override |
| `BAND_<NAME>_COLORMAP` | per band | Colormap override: `radar_rain`, `ir_enhanced`, `temperature`, `wind`, `plasma`, `viridis`, `greyscale` |
| `BAND_<NAME>_INVERT` | per band | Flip a band's colormap direction (`true`/`false`) |
| `BAND_<NAME>_NODATA_COLOR` | per band | No-data (NaN) color, `#RRGGBB[AA]`; empty = transparent. Default `#9e9e9e` set for `radar` |
| `GCS_ANONYMOUS` | — | Force unauthenticated GCS access |
| `GCP_CREDENTIALS_B64` | — | Base64 service account JSON (Cloud Run) |
| `AIRPORTS_AWC_URL` | AWC bulk cache URL | Fallback source for the live station list |
| `AIRPORTS_REFRESH_MINUTES` | `30` | /airports background refresh interval |
| `AIRPORTS_MAX_REPORT_AGE` | `3h` | Max report age for a station to be listed (AWC fallback) |
| `METAR_PQ_BUCKET` | `gs://eumetsat_mtg_preprocess` | Bucket holding the `global_live_*.pq` snapshots |
| `METAR_PQ_PREFIX` | `inference_h5_global` | Prefix of the `global_live_*.pq` snapshots |
| `METAR_PQ_MAX_AGE` | `6h` | Max age of the newest pq before falling back to AWC (`0` disables) |

## API Endpoints

Same surface as lightning-server-go:

| Endpoint | Description |
|---|---|
| `GET /` | API info |
| `GET /health` | Health check |
| `GET /bands` | Band configs (incl. raster band index) |
| `GET /times` | Generated hourly timestamps |
| `GET /available` | Latest run + its timesteps |
| `GET /airports` | METAR stations present in the live dataset (pq snapshot, gzip+ETag) |
| `GET /history/dates` | Dates with data |
| `GET /history/dates/{YYYY-MM-DD}` | Runs valid on a date |
| `GET /tiles/{z}/{x}/{y}.png` | XYZ tile (PNG) |
| `GET /tilejson` | TileJSON |
| `GET /bounds`, `/info` | COG metadata |
| `GET /point` | Time series at a coordinate |
| `GET /preview` | Full-globe PNG |
| `GET /cache/stats`, `/cache/clear` | Tile cache management |

### Example requests

```
GET /available?days=7
→ { "run_time": "20260823_1500", "count": 24, "timestamps": [
     { "timestamp": "202608231500", "available_bands": ["sat_ch0","sat_ch1"], ... } ] }

GET /tiles/3/4/3.png?band=sat_ch1&time=202608231500&run_time=20260823_1500
GET /tiles/4/8/5.png?band=radar_dbz&time=202608231500&run_time=20260823_1500
GET /point?lat=48.85&lon=2.35&band=sat_ch0
GET /point?lat=48.86&lon=2.35&band=metar_tmpc,metar_dwpc&steps=all&run_time=20260823_1500
GET /point?lat=48.86&lon=2.35&band=radar_dbz&steps=all
```

### METAR airports

`GET /airports` returns only the stations that **actually have data in the
live dataset** (~5k stations), so users can only pick points with a real
forecast behind them:

- Primary source is the preprocessing pipeline's hourly parquet snapshot
  `gs://eumetsat_mtg_preprocess/inference_h5_global/global_live_<YYYYMMDD_HH00>.pq`
  (configure with `METAR_PQ_BUCKET` / `METAR_PQ_PREFIX`) — the exact station
  set that fed the live metar COGs. The newest `.pq` is picked on every
  `AIRPORTS_REFRESH_MINUTES` (30) background refresh; `lat`/`lon` come from
  the parquet rows (newest observation wins per station), names/countries
  from the embedded registry `data/airports.json` (regenerate with
  `python3 scripts/fetch_airports.py`). Stations with junk coordinates
  (the `-99.99` sentinel) fall back to registry coordinates.
- Fallback when the bucket is unreachable: AWC's bulk metar cache
  (`AIRPORTS_AWC_URL`, same source as the dataset generator's
  `fetch_latest_global`, reports ≤ `AIRPORTS_MAX_REPORT_AGE` old).
- Responses are pre-rendered per refresh: gzip + per-snapshot ETag + 15 min
  browser cache. `X-Airports-Live: true|false` tells whether the payload is
  a live snapshot or the registry fallback (served until the first
  successful fetch; stale list is kept while sources are unreachable),
  `X-Airports-Source` names the winning source and `X-Airports-Data-Time`
  the pq run hour. The JSON payload also carries `source` and `data_time`.

## Deployment

CI/CD: [.github/workflows/deploy-global-server.yml](../.github/workflows/deploy-global-server.yml)
builds the Docker image (multi-stage, GDAL via cgo), pushes it to Artifact
Registry (`europe-west3/flashnet-repo`) and deploys to **Cloud Run** as
`global-server-go` (2 Gi / 2 CPU, 0–4 instances, unauthenticated ingress).

## License

ISC
