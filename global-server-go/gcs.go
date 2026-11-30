package main

// ============================================================================
// gcs.go — Google Cloud Storage operations (listing, URL building, auth)
// ============================================================================

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	storagev1 "google.golang.org/api/storage/v1"
)

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

var (
	gcsBucketName     string
	gcsBucketNameOnce sync.Once
	tsToH5Subfolder   = sync.Map{} // map[timestamp]string
	gcsService        *storagev1.Service
	gcsServiceOnce    sync.Once
)

// gdalUseVSICurl is set when no GCS credentials are available: GDAL then
// reads the (public) bucket over plain HTTPS via /vsicurl/ instead of the
// authenticated /vsigs/ filesystem.
var gdalUseVSICurl = false

// buildVSUrl returns a GDAL virtual-file URL for a bucket-relative path.
func buildVSUrl(bucket, path string) string {
	if gdalUseVSICurl {
		return fmt.Sprintf("/vsicurl/https://storage.googleapis.com/%s/%s", bucket, path)
	}
	return fmt.Sprintf("/vsigs/%s/%s", bucket, path)
}

func getBucketName() string {
	gcsBucketNameOnce.Do(func() {
		url := BucketBaseURL
		if strings.HasPrefix(url, "gs://") {
			gcsBucketName = strings.SplitN(strings.TrimPrefix(url, "gs://"), "/", 2)[0]
		} else if strings.Contains(url, "storage.googleapis.com/") {
			gcsBucketName = strings.SplitN(strings.TrimPrefix(url, "https://storage.googleapis.com/"), "/", 2)[0]
		} else {
			gcsBucketName = url
		}
	})
	return gcsBucketName
}

func getGCSService() *storagev1.Service {
	gcsServiceOnce.Do(func() {
		ctx := context.Background()
		useAnonymous := func() bool {
			if v := os.Getenv("GCS_ANONYMOUS"); v == "1" || v == "true" {
				return true
			}
			if _, err := google.FindDefaultCredentials(ctx); err != nil {
				return true // no credentials at all — public buckets still work
			}
			return false
		}
		var svc *storagev1.Service
		var err error
		if useAnonymous() {
			log.Println("[INIT] Using anonymous GCS access (public bucket)")
			svc, err = storagev1.NewService(ctx, option.WithoutAuthentication())
		} else {
			svc, err = storagev1.NewService(ctx)
		}
		if err != nil {
			log.Fatalf("Failed to create GCS service: %v", err)
		}
		gcsService = svc
	})
	return gcsService
}

// ---------------------------------------------------------------------------
// URL building
// ---------------------------------------------------------------------------

// RegionalFlash writes single-band COGs using dashed date/run folders and the
// .tiff extension:
//
//	forecasts/YYYY-MM-DD/YYYY-MM-DD_HH-MM/forecast_{YYYYMMDDHHMM}_{band}.tiff
var runFolderRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}_\d{2}-\d{2}$`)
var forecastFileRe = regexp.MustCompile(`forecast_(\d{12})_([^.]+)\.tiff$`)
var forecastFileReFlat = regexp.MustCompile(`forecasts/[^/]+/forecast_(\d{12})_([^.]+)\.tiff$`)
var forecastNestedRe = regexp.MustCompile(`^forecasts/(\d{4}-\d{2}-\d{2})/(\d{4}-\d{2}-\d{2}_\d{2}-\d{2})/forecast_(\d{12})_([^.]+)\.tiff$`)

// cogBlobPath builds the bucket-relative object path for a RegionalFlash COG.
func cogBlobPath(timestamp, band, runTime string) string {
	fileBand := band
	if _, cfg, ok := resolveBand(band); ok {
		fileBand = cfg.FileBand
	}

	if runTime != "" {
		runDate := extractRunDate(runTime)
		return fmt.Sprintf("forecasts/%s/%s/forecast_%s_%s.tiff",
			runDate, runTime, timestamp, fileBand)
	}

	// Fallback: discover run subfolder via GCS scan
	if h5Sub, ok := findH5Subfolder(timestamp); ok {
		runDate := extractRunDate(h5Sub)
		return fmt.Sprintf("forecasts/%s/%s/forecast_%s_%s.tiff",
			runDate, h5Sub, timestamp, fileBand)
	}

	// Fallback to flat dashed date layout
	dateFolder := dashedDateFromTimestamp(timestamp)
	return fmt.Sprintf("forecasts/%s/forecast_%s_%s.tiff",
		dateFolder, timestamp, fileBand)
}

func dashedDateFromTimestamp(ts string) string {
	if len(ts) >= 8 {
		return fmt.Sprintf("%s-%s-%s", ts[:4], ts[4:6], ts[6:8])
	}
	return ts
}

// getCOGUrl generates the /vsigs/ (or /vsicurl/) URL for a given timestamp and
// logical band (e.g. "radar" → forecast_{ts}_radar.tiff).
// When run_time is provided, it builds the path directly (skipping GCS scan).
func getCOGUrl(timestamp, band, runTime string) string {
	return buildVSUrl(getBucketName(), cogBlobPath(timestamp, band, runTime))
}

// findH5Subfolder finds the latest run subfolder (YYYY-MM-DD_HH-MM) for a given
// forecast timestamp. Searches the timestamp's date folder and the two previous days.
func findH5Subfolder(timestamp string) (string, bool) {
	if v, ok := tsToH5Subfolder.Load(timestamp); ok {
		return v.(string), true
	}

	tsDate := dashedDateFromTimestamp(timestamp)
	tsDt, err := time.Parse("2006-01-02", tsDate)
	if err != nil {
		return "", false
	}

	bucket := getBucketName()
	svc := getGCSService()
	ctx := context.Background()

	var bestSub string
	// Search timestamp's own date and two previous days (dashed forecasts/YYYY-MM-DD/).
	for offset := 0; offset < 3; offset++ {
		dateFolder := tsDt.AddDate(0, 0, -offset).Format("2006-01-02")
		prefix := fmt.Sprintf("forecasts/%s/", dateFolder)

		resp, err := svc.Objects.List(bucket).Prefix(prefix).MaxResults(1000).Context(ctx).Do()
		if err != nil {
			log.Printf("Warning: GCS list error for %s: %v", prefix, err)
			continue
		}

		for _, obj := range resp.Items {
			// Nested run-folder layout: forecasts/YYYY-MM-DD/YYYY-MM-DD_HH-MM/forecast_{ts}_{band}.tiff
			if m := forecastNestedRe.FindStringSubmatch(obj.Name); m != nil && m[3] == timestamp {
				if m[2] > bestSub {
					bestSub = m[2]
				}
			}
		}
	}

	if bestSub != "" {
		tsToH5Subfolder.Store(timestamp, bestSub)
		return bestSub, true
	}

	return "", false
}

// verifyCogFileReady checks that a COG file exists and has a reasonable size.
func verifyCogFileReady(timestamp, band, runTime string) bool {
	bucket := getBucketName()
	svc := getGCSService()
	ctx := context.Background()

	blobName := cogBlobPath(timestamp, band, runTime)

	for attempt := 0; attempt < 3; attempt++ {
		obj, err := svc.Objects.Get(bucket, blobName).Context(ctx).Do()
		if err == nil && obj.Size >= 1000 {
			return true
		}
		if attempt < 2 {
			time.Sleep(1 * time.Second)
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Bucket listing types
// ---------------------------------------------------------------------------

type TimestampInfo struct {
	Timestamp      string   `json:"timestamp"`
	Datetime       string   `json:"datetime"`
	DateFolder     string   `json:"date_folder,omitempty"`
	AvailableBands []string `json:"available_bands"`
	RunTime        string   `json:"run_time,omitempty"`
	TiffURL        string   `json:"tiff_url,omitempty"`
}

type AvailableResponse struct {
	Timestamps []TimestampInfo `json:"timestamps"`
	Count      int             `json:"count"`
	AllBands   []string        `json:"all_bands"`
	RunTime    string          `json:"run_time,omitempty"`
}

type HistoryDateInfo struct {
	Date        string `json:"date"`
	DisplayDate string `json:"display_date"`
	DayOfWeek   string `json:"day_of_week"`
	ShortDate   string `json:"short_date"`
}

type HistoryDatesResponse struct {
	Dates []HistoryDateInfo `json:"dates"`
	Count int               `json:"count"`
}

type HistoryRunTimestamp struct {
	Timestamp      string   `json:"timestamp"`
	Datetime       string   `json:"datetime"`
	RunTime        string   `json:"run_time,omitempty"`
	DateFolder     string   `json:"date_folder,omitempty"`
	AvailableBands []string `json:"available_bands"`
	TiffURL        string   `json:"tiff_url,omitempty"`
}

type HistoryRun struct {
	RunTime        string                `json:"run_time"`
	DateFolder     string                `json:"date_folder"`
	Timestamps     []HistoryRunTimestamp `json:"timestamps"`
	Count          int                   `json:"count"`
	AvailableBands []string              `json:"available_bands"`
}

type HistoryDateResponse struct {
	Date           string       `json:"date"`
	Runs           []HistoryRun `json:"runs"`
	TotalRuns      int          `json:"total_runs"`
	TotalTimesteps int          `json:"total_timesteps"`
}

// fileBandFilter resolves the `band` query parameter (canonical band name,
// legacy alias, file band suffix, or "any") to the file band suffix used to
// filter files.
func fileBandFilter(band string) string {
	if band == "any" || band == "" {
		return "any"
	}
	if _, cfg, ok := resolveBand(band); ok {
		return cfg.FileBand
	}
	return band // treat as a raw file band suffix
}

// ---------------------------------------------------------------------------
// RegionalFlash atomic manifest (forecasts/latest.json)
// ---------------------------------------------------------------------------

type latestManifest struct {
	RunID string `json:"run_id"`
	Steps []struct {
		Files map[string]struct {
			Filename string `json:"filename"`
		} `json:"files"`
	} `json:"steps"`
}

// parseLatestManifest parses RegionalFlash's forecasts/latest.json payload into
// (runID, timestamp → set of file bands).
func parseLatestManifest(body []byte) (string, map[string]map[string]bool, bool) {
	var mf latestManifest
	if err := json.Unmarshal(body, &mf); err != nil {
		return "", nil, false
	}
	if !runFolderRe.MatchString(mf.RunID) || len(mf.Steps) == 0 {
		return "", nil, false
	}

	tsBands := make(map[string]map[string]bool)
	for _, step := range mf.Steps {
		for _, f := range step.Files {
			m := forecastFileRe.FindStringSubmatch(f.Filename)
			if m == nil {
				continue
			}
			ts, foundBand := m[1], m[2]
			if tsBands[ts] == nil {
				tsBands[ts] = make(map[string]bool)
			}
			tsBands[ts][foundBand] = true
		}
	}
	if len(tsBands) == 0 {
		return "", nil, false
	}
	return mf.RunID, tsBands, true
}

// readLatestManifest fetches forecasts/latest.json (written atomically by
// RegionalFlash once every COG in the run has finished uploading).
func readLatestManifest(ctx context.Context, svc *storagev1.Service, bucket string) (string, map[string]map[string]bool, bool) {
	resp, err := svc.Objects.Get(bucket, "forecasts/latest.json").Context(ctx).Download()
	if err != nil {
		return "", nil, false
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", nil, false
	}
	return parseLatestManifest(body)
}

// ---------------------------------------------------------------------------
// /available — scan bucket for latest run's timesteps
// ---------------------------------------------------------------------------

func handleAvailable(ctx context.Context, days int, band string) (*AvailableResponse, error) {
	bucket := getBucketName()
	svc := getGCSService()
	now := time.Now().UTC()
	filter := fileBandFilter(band)

	timestampBands := make(map[string]map[string]bool) // timestamp → set of file bands
	var latestSub string

	// Fast path: read RegionalFlash's atomic forecasts/latest.json manifest
	// (single GCS GET, guaranteed complete run even if older than `days`).
	if runID, mfBands, ok := readLatestManifest(ctx, svc, bucket); ok {
		latestSub = runID
		timestampBands = mfBands
		for ts := range timestampBands {
			tsToH5Subfolder.Store(ts, latestSub)
		}
		tileCache.InvalidateRun(latestSub)
		log.Printf("/available: using latest.json run '%s'", latestSub)
	} else {
		// Fallback: scan dashed forecasts/YYYY-MM-DD/ folders across `days`
		var allRunSubfolders []string
		var flatPrefixFallback string

		for i := -1; i < days; i++ {
			d := now.AddDate(0, 0, -i)
			dateFolder := d.Format("2006-01-02")
			datePrefix := fmt.Sprintf("forecasts/%s/", dateFolder)

			resp, err := svc.Objects.List(bucket).Prefix(datePrefix).Delimiter("/").MaxResults(1000).Context(ctx).Do()
			if err != nil {
				log.Printf("Warning: GCS list error for %s: %v", datePrefix, err)
				continue
			}

			for _, p := range resp.Prefixes {
				sub := strings.TrimSuffix(p, "/")
				if idx := strings.LastIndex(sub, "/"); idx >= 0 {
					sub = sub[idx+1:]
				}
				if runFolderRe.MatchString(sub) {
					allRunSubfolders = append(allRunSubfolders, sub)
				}
			}

			if len(resp.Prefixes) == 0 && len(resp.Items) > 0 && flatPrefixFallback == "" {
				flatPrefixFallback = datePrefix
			}
		}

		if len(allRunSubfolders) > 0 {
			sort.Sort(sort.Reverse(sort.StringSlice(allRunSubfolders)))
			latestSub = allRunSubfolders[0]
			log.Printf("/available: using latest scanned run '%s'", latestSub)

			tileCache.InvalidateRun(latestSub)

			runDate := extractRunDate(latestSub)
			runPrefix := fmt.Sprintf("forecasts/%s/%s/", runDate, latestSub)

			resp, err := svc.Objects.List(bucket).Prefix(runPrefix).MaxResults(1000).Context(ctx).Do()
			if err != nil {
				return nil, fmt.Errorf("error listing run files: %v", err)
			}

			for _, obj := range resp.Items {
				m := forecastFileRe.FindStringSubmatch(obj.Name)
				if m == nil {
					continue
				}
				ts, foundBand := m[1], m[2]
				tsToH5Subfolder.Store(ts, latestSub)
				if timestampBands[ts] == nil {
					timestampBands[ts] = make(map[string]bool)
				}
				timestampBands[ts][foundBand] = true
			}
		} else if flatPrefixFallback != "" {
			resp, err := svc.Objects.List(bucket).Prefix(flatPrefixFallback).MaxResults(1000).Context(ctx).Do()
			if err != nil {
				return nil, fmt.Errorf("error listing flat files: %v", err)
			}

			for _, obj := range resp.Items {
				m := forecastFileReFlat.FindStringSubmatch(obj.Name)
				if m == nil {
					continue
				}
				ts, foundBand := m[1], m[2]
				if timestampBands[ts] == nil {
					timestampBands[ts] = make(map[string]bool)
				}
				timestampBands[ts][foundBand] = true
			}
		}
	}

	// Convert to sorted list (applying optional band filter for staggered obs/CERRA steps)
	var timestamps []string
	for ts, fbSet := range timestampBands {
		if filter != "any" && !fbSet[filter] {
			continue
		}
		timestamps = append(timestamps, ts)
	}
	sort.Strings(timestamps)

	var result []TimestampInfo
	for _, ts := range timestamps {
		bands := logicalBandsFor(timestampBands[ts])
		if len(bands) == 0 {
			continue
		}

		dt, err := parseTimestamp(ts)
		if err != nil {
			continue
		}

		var tiffURL string
		if latestSub != "" {
			runDate := extractRunDate(latestSub)
			tiffURL = fmt.Sprintf("https://storage.googleapis.com/%s/forecasts/%s/%s/forecast_%s_{band}.tiff",
				bucket, runDate, latestSub, ts)
		} else {
			tiffURL = fmt.Sprintf("https://storage.googleapis.com/%s/forecasts/%s/forecast_%s_{band}.tiff",
				bucket, dashedDateFromTimestamp(ts), ts)
		}

		result = append(result, TimestampInfo{
			Timestamp:      ts,
			Datetime:       dt.Format("2006-01-02T15:04:05Z"),
			AvailableBands: bands,
			RunTime:        latestSub,
			TiffURL:        tiffURL,
		})
	}

	return &AvailableResponse{
		Timestamps: result,
		Count:      len(result),
		AllBands:   bandNames(),
		RunTime:    latestSub,
	}, nil
}

// logicalBandsFor maps a set of file bands found in the bucket to the logical
// bands the server can serve from them.
func logicalBandsFor(fileBands map[string]bool) []string {
	set := make(map[string]bool)
	for fb := range fileBands {
		for _, logical := range fileBandToLogical[fb] {
			set[logical] = true
		}
	}
	out := make([]string, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// /history/dates — list dates that have data
// ---------------------------------------------------------------------------

func handleHistoryDates(ctx context.Context, days int) (*HistoryDatesResponse, error) {
	bucket := getBucketName()
	svc := getGCSService()
	now := time.Now().UTC()

	var dates []HistoryDateInfo

	for i := -1; i < days; i++ {
		d := now.AddDate(0, 0, -i)
		// Dashed date folder: forecasts/YYYY-MM-DD/
		dateFolder := d.Format("2006-01-02")
		datePrefix := fmt.Sprintf("forecasts/%s/", dateFolder)

		resp, err := svc.Objects.List(bucket).Prefix(datePrefix).Delimiter("/").MaxResults(1).Context(ctx).Do()
		if err != nil {
			continue
		}

		hasData := len(resp.Items) > 0 || len(resp.Prefixes) > 0
		if hasData {
			dates = append(dates, HistoryDateInfo{
				Date:        dateFolder,
				DisplayDate: d.Format("Monday 02 January 2006"),
				DayOfWeek:   d.Format("Mon"),
				ShortDate:   d.Format("02/01"),
			})
		}
	}

	return &HistoryDatesResponse{
		Dates: dates,
		Count: len(dates),
	}, nil
}

// listRunTimestamps lists the (deduplicated) forecast timesteps of one run
// folder (run_time = "YYYY-MM-DD_HH-MM"). Used by /point when the client pins a
// specific run. Returns an error only when the bucket listing fails; a run
// with no matching files yields an empty slice.
func listRunTimestamps(ctx context.Context, runTime string) ([]TimestampInfo, error) {
	bucket := getBucketName()
	svc := getGCSService()

	runDate := extractRunDate(runTime)
	runPrefix := fmt.Sprintf("forecasts/%s/%s/", runDate, runTime)

	resp, err := svc.Objects.List(bucket).Prefix(runPrefix).MaxResults(1000).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("error listing run %s: %v", runTime, err)
	}

	tsBands := make(map[string]map[string]bool)
	for _, obj := range resp.Items {
		m := forecastFileRe.FindStringSubmatch(obj.Name)
		if m == nil {
			continue
		}
		ts, foundBand := m[1], m[2]
		tsToH5Subfolder.Store(ts, runTime)
		if tsBands[ts] == nil {
			tsBands[ts] = make(map[string]bool)
		}
		tsBands[ts][foundBand] = true
	}

	var tsList []string
	for ts := range tsBands {
		tsList = append(tsList, ts)
	}
	sort.Strings(tsList)

	var result []TimestampInfo
	for _, ts := range tsList {
		dt, err := parseTimestamp(ts)
		if err != nil {
			continue
		}
		result = append(result, TimestampInfo{
			Timestamp:      ts,
			Datetime:       dt.Format("2006-01-02T15:04:05Z"),
			AvailableBands: logicalBandsFor(tsBands[ts]),
			RunTime:        runTime,
		})
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// /history/dates/{date} — get runs for a specific date
// ---------------------------------------------------------------------------

func handleHistoryDateRuns(ctx context.Context, date, band string) (*HistoryDateResponse, error) {
	bucket := getBucketName()
	svc := getGCSService()

	reqDt, err := time.Parse("2006-01-02", date)
	if err != nil {
		return nil, fmt.Errorf("invalid date")
	}

	// Compact YYYYMMDD for comparing against ts[:8] inside forecast_{ts}_{band}.tiff
	reqDateCompact := reqDt.Format("20060102")

	// Scan requested date + 2 previous days (dashed forecasts/YYYY-MM-DD/).
	var scanDates []string
	for offset := 0; offset < 3; offset++ {
		scanDates = append(scanDates, reqDt.AddDate(0, 0, -offset).Format("2006-01-02"))
	}

	filter := fileBandFilter(band)

	var runs []HistoryRun

	for _, scanDate := range scanDates {
		datePrefix := fmt.Sprintf("forecasts/%s/", scanDate)

		// List subfolders
		resp, err := svc.Objects.List(bucket).Prefix(datePrefix).Delimiter("/").MaxResults(100).Context(ctx).Do()
		if err != nil {
			continue
		}

		if len(resp.Prefixes) == 0 {
			// Flat layout
			runTimestamps, allBands := scanRunTimestamps(ctx, svc, bucket, datePrefix, reqDateCompact, filter, "", scanDate)
			if len(runTimestamps) > 0 {
				runs = append(runs, HistoryRun{
					RunTime:        "",
					DateFolder:     scanDate,
					Timestamps:     runTimestamps,
					Count:          len(runTimestamps),
					AvailableBands: allBands,
				})
			}
		} else {
			// Nested run-folder layout: each matching prefix is a run (YYYY-MM-DD_HH-MM)
			subs := make([]string, 0, len(resp.Prefixes))
			for _, p := range resp.Prefixes {
				sub := strings.TrimSuffix(p, "/")
				if idx := strings.LastIndex(sub, "/"); idx >= 0 {
					sub = sub[idx+1:]
				}
				if runFolderRe.MatchString(sub) {
					subs = append(subs, sub)
				}
			}
			sort.Strings(subs)

			for _, sub := range subs {
				runPrefix := fmt.Sprintf("forecasts/%s/%s/", scanDate, sub)
				runTimestamps, allBands := scanRunTimestamps(ctx, svc, bucket, runPrefix, reqDateCompact, filter, sub, scanDate)
				if len(runTimestamps) > 0 {
					runs = append(runs, HistoryRun{
						RunTime:        sub,
						DateFolder:     scanDate,
						Timestamps:     runTimestamps,
						Count:          len(runTimestamps),
						AvailableBands: allBands,
					})
				}
			}
		}
	}

	totalTimesteps := 0
	for _, r := range runs {
		totalTimesteps += r.Count
	}

	return &HistoryDateResponse{
		Date:           date,
		Runs:           runs,
		TotalRuns:      len(runs),
		TotalTimesteps: totalTimesteps,
	}, nil
}

// scanRunTimestamps lists files under a prefix and extracts timestamps for the
// requested date. `filter` is a file band suffix ("radar", "t2m", …) or "any".
// `reqDate` is a compact date (YYYYMMDD).
func scanRunTimestamps(ctx context.Context, svc *storagev1.Service, bucket, prefix, reqDate, filter, runTime, scanDate string) ([]HistoryRunTimestamp, []string) {
	resp, err := svc.Objects.List(bucket).Prefix(prefix).MaxResults(1000).Context(ctx).Do()
	if err != nil {
		return nil, nil
	}

	tsBands := make(map[string]map[string]bool)
	for _, obj := range resp.Items {
		m := forecastFileRe.FindStringSubmatch(obj.Name)
		if m == nil {
			continue
		}
		ts, foundBand := m[1], m[2]

		// Only include timestamps on the requested date (compact YYYYMMDD)
		if ts[:8] != reqDate {
			continue
		}
		if filter != "any" && foundBand != filter {
			continue
		}
		if tsBands[ts] == nil {
			tsBands[ts] = make(map[string]bool)
		}
		tsBands[ts][foundBand] = true
	}

	var tsList []string
	for ts := range tsBands {
		tsList = append(tsList, ts)
	}
	sort.Strings(tsList)

	var result []HistoryRunTimestamp
	allBandsSet := make(map[string]bool)
	for _, ts := range tsList {
		dt, err := parseTimestamp(ts)
		if err != nil {
			continue
		}
		bands := logicalBandsFor(tsBands[ts])
		for _, b := range bands {
			allBandsSet[b] = true
		}

		var tiffURL string
		if runTime != "" {
			tiffURL = fmt.Sprintf("https://storage.googleapis.com/%s/forecasts/%s/%s/forecast_%s_{band}.tiff",
				bucket, scanDate, runTime, ts)
			tsToH5Subfolder.Store(ts, runTime)
		} else {
			tiffURL = fmt.Sprintf("https://storage.googleapis.com/%s/forecasts/%s/forecast_%s_{band}.tiff",
				bucket, scanDate, ts)
		}

		result = append(result, HistoryRunTimestamp{
			Timestamp:      ts,
			Datetime:       dt.Format("2006-01-02T15:04:05Z"),
			RunTime:        runTime,
			DateFolder:     scanDate,
			AvailableBands: bands,
			TiffURL:        tiffURL,
		})
	}

	allBands := make([]string, 0, len(allBandsSet))
	for b := range allBandsSet {
		allBands = append(allBands, b)
	}
	sort.Strings(allBands)

	return result, allBands
}

// ---------------------------------------------------------------------------
// GDAL GCS auth setup (mirrors the Python _get_gcs_access_token)
// ---------------------------------------------------------------------------

func setupGDALGCSAuth() {
	// Option 1: GCP_CREDENTIALS_B64
	if credsB64 := os.Getenv("GCP_CREDENTIALS_B64"); credsB64 != "" {
		credsJSON, err := base64.StdEncoding.DecodeString(credsB64)
		if err == nil {
			setupFromCredsJSON(credsJSON)
			return
		}
		log.Printf("[INIT] Failed to decode GCP_CREDENTIALS_B64: %v", err)
	}

	// Option 2: GCP_CREDENTIALS (raw JSON)
	if credsJSON := os.Getenv("GCP_CREDENTIALS"); credsJSON != "" {
		setupFromCredsJSON([]byte(credsJSON))
		return
	}

	// Option 3: Running on GCP (Cloud Run). GDAL's /vsigs/ has a built-in
	// metadata-server auth path, but its container auto-detection fails
	// (/sys/class/dmi/id/product_name does not exist) — force it with
	// CPL_MACHINE_IS_GCE. GDAL then fetches and refreshes tokens itself.
	// The Go GCS client already uses ADC independently.
	os.Setenv("CPL_MACHINE_IS_GCE", "YES")
	log.Println("[INIT] Enabled GDAL metadata-server auth (CPL_MACHINE_IS_GCE)")
}

func setupFromCredsJSON(credsJSON []byte) {
	var creds struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
	}
	if err := json.Unmarshal(credsJSON, &creds); err != nil {
		log.Printf("[INIT] Failed to parse credentials JSON: %v", err)
		return
	}
	if creds.PrivateKey == "" || creds.ClientEmail == "" {
		log.Println("[INIT] Credentials missing private_key or client_email")
		return
	}

	// Write private key to temp file for GDAL
	tmpFile, err := os.CreateTemp("", "gdal-key-*.pem")
	if err != nil {
		log.Printf("[INIT] Failed to create temp key file: %v", err)
		return
	}
	tmpFile.WriteString(creds.PrivateKey)
	tmpFile.Close()

	os.Setenv("GS_OAUTH2_PRIVATE_KEY_FILE", tmpFile.Name())
	os.Setenv("GS_OAUTH2_CLIENT_EMAIL", creds.ClientEmail)
	log.Printf("[INIT] Configured GDAL with service account: %s", creds.ClientEmail)
}

func getMetadataToken() (string, bool) {
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest("GET", "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token", nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Metadata-Flavor", "Google")

	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", false
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", false
	}

	var tokenData struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokenData); err != nil {
		return "", false
	}
	return tokenData.AccessToken, true
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func parseTimestamp(ts string) (time.Time, error) {
	return time.Parse("200601021504", ts)
}
