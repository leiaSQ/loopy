// Package gtfs reads WMATA's static bus GTFS and keeps a dated history of it.
package gtfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const BusStaticURL = "https://api.wmata.com/gtfs/bus-gtfs-static.zip"

// Fetch downloads the static feed into <dir>/gtfs/bus/<YYYY-MM-DD>.zip and reports the
// path. If the download is byte-identical to the newest archived zip, nothing is
// written and that zip's path is returned with fresh=false.
//
// Every distinct zip is kept because trip_ids are only meaningful against the GTFS that
// was in service when the RT data was recorded; a schedule change renumbers them, and
// matching last month's positions against today's zip silently drops most trips.
func Fetch(ctx context.Context, dir, url, apiKey string, now time.Time) (path string, fresh bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false, err
	}
	if apiKey != "" {
		req.Header.Set("api_key", apiKey)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<30))
	if err != nil {
		return "", false, err
	}
	if !bytes.HasPrefix(body, []byte("PK")) {
		return "", false, fmt.Errorf("GET %s: response is not a zip (%d bytes)", url, len(body))
	}

	archive := filepath.Join(dir, "gtfs", "bus")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		return "", false, err
	}
	if latest, ok := Latest(dir); ok {
		old, err := os.ReadFile(latest.Path)
		if err == nil && sha256.Sum256(old) == sha256.Sum256(body) {
			return latest.Path, false, nil
		}
	}
	path = filepath.Join(archive, now.Format(time.DateOnly)+".zip")
	tmp := path + ".part"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return "", false, err
	}
	return path, true, os.Rename(tmp, path)
}

// Version is one archived static feed and the date it was fetched.
type Version struct {
	Path    string
	Fetched time.Time
}

// Versions lists archived feeds, oldest first.
func Versions(dir string) []Version {
	files, _ := filepath.Glob(filepath.Join(dir, "gtfs", "bus", "*.zip"))
	var out []Version
	for _, f := range files {
		d, err := time.ParseInLocation(time.DateOnly, strings.TrimSuffix(filepath.Base(f), ".zip"), time.Local)
		if err == nil {
			out = append(out, Version{Path: f, Fetched: d})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fetched.Before(out[j].Fetched) })
	return out
}

func Latest(dir string) (Version, bool) {
	vs := Versions(dir)
	if len(vs) == 0 {
		return Version{}, false
	}
	return vs[len(vs)-1], true
}

// For returns the feed that was current on day (YYYY-MM-DD): the newest one fetched on
// or before it. A day earlier than every archived feed gets the oldest, with ok=false so
// the caller can warn that the match may be poor.
func For(dir, day string) (v Version, ok bool, err error) {
	d, err := time.ParseInLocation(time.DateOnly, day, time.Local)
	if err != nil {
		return Version{}, false, err
	}
	vs := Versions(dir)
	if len(vs) == 0 {
		return Version{}, false, fmt.Errorf("no static GTFS in %s; run: loopy fetch gtfs",
			filepath.Join(dir, "gtfs", "bus"))
	}
	for i := len(vs) - 1; i >= 0; i-- {
		if !vs[i].Fetched.After(d) {
			return vs[i], true, nil
		}
	}
	return vs[0], false, nil
}
