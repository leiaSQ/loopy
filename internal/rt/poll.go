package rt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	gtfsrt "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
)

// WMATA's bus feeds. Both want the key in an api_key header.
const (
	BusVehiclePositionsURL = "https://api.wmata.com/gtfs/bus-gtfsrt-vehiclepositions.pb"
	BusTripUpdatesURL      = "https://api.wmata.com/gtfs/bus-gtfsrt-tripupdates.pb"
)

// Poller fetches one feed on a fixed interval and archives every snapshot whose header
// timestamp is new.
type Poller struct {
	URL      string
	APIKey   string
	Interval time.Duration
	MaxBack  time.Duration // cap on error backoff
	Out      *Writer
	Log      *log.Logger
	StatsLog time.Duration // how often to print counters; 0 = never

	client http.Client
}

// ErrAuth is returned when the API rejects the key. Retrying would only burn quota.
var ErrAuth = errors.New("WMATA API rejected the key (HTTP 401/403); check WMATA_API_KEY")

type pollStats struct {
	written, dupes, failed int
	bytes                  int64
	vehicles               int
}

// Run polls until ctx is cancelled, then closes the archive cleanly.
//
// Polls are scheduled on a fixed grid, not "interval after the last one finished", so a
// slow response does not drift the sampling rate. A missed slot is skipped, not queued.
func (p *Poller) Run(ctx context.Context) error {
	defer p.Out.Close()
	if p.client.Timeout == 0 {
		// Generous: a slow response only skips grid slots (one request is in flight
		// at a time), while a timeout throws away a snapshot already mostly received.
		p.client.Timeout = max(p.Interval*4, 30*time.Second)
	}

	var (
		st       pollStats
		lastTS   uint64
		failures int
	)
	statsAt := time.Now().Add(p.StatsLog)
	next := time.Now()
	for {
		if err := sleepUntil(ctx, next); err != nil {
			return nil
		}
		now := time.Now()
		next = next.Add(p.Interval)
		for !next.After(now) {
			next = next.Add(p.Interval)
		}

		raw, ts, nveh, err := p.fetch(ctx)
		switch {
		case errors.Is(err, ErrAuth):
			return err
		case ctx.Err() != nil:
			return nil
		case err != nil:
			st.failed++
			failures++
			// Exponential backoff on consecutive failures, so an outage does not turn
			// into 17k failed calls a day against the quota.
			wait := min(p.Interval<<min(failures, 10), p.MaxBack)
			p.Log.Printf("poll failed (%d in a row), retrying in %s: %v", failures, wait, err)
			next = time.Now().Add(wait)
			continue
		}
		failures = 0

		if ts != 0 && ts == lastTS {
			st.dupes++
		} else {
			if err := p.Out.Write(raw, now); err != nil {
				return fmt.Errorf("archive: %w", err)
			}
			lastTS = ts
			st.written++
			st.bytes += int64(len(raw))
			st.vehicles = nveh
		}

		if p.StatsLog > 0 && now.After(statsAt) {
			p.Log.Printf("written=%d dupes=%d failed=%d raw=%.1fMB vehicles(last)=%d feed-age=%s",
				st.written, st.dupes, st.failed, float64(st.bytes)/1e6, st.vehicles,
				now.Sub(time.Unix(int64(lastTS), 0)).Round(time.Second))
			statsAt = now.Add(p.StatsLog)
		}
	}
}

// fetch downloads and decodes one snapshot. Decoding every snapshot is not needed for
// archiving, but it rejects an HTML error page served with a 200 and supplies the header
// timestamp for de-duplication.
func (p *Poller) fetch(ctx context.Context) (raw []byte, ts uint64, nveh int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	req.Header.Set("api_key", p.APIKey)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, 0, 0, err
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, 0, 0, ErrAuth
	case resp.StatusCode == http.StatusTooManyRequests:
		retry := resp.Header.Get("Retry-After")
		if s, err := strconv.Atoi(retry); err == nil {
			_ = sleepUntil(ctx, time.Now().Add(time.Duration(s)*time.Second))
		}
		return nil, 0, 0, fmt.Errorf("rate limited (429, Retry-After %q)", retry)
	case resp.StatusCode != http.StatusOK:
		return nil, 0, 0, fmt.Errorf("HTTP %s", resp.Status)
	}

	raw, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, 0, 0, err
	}
	var msg gtfsrt.FeedMessage
	if err := unmarshal(raw, &msg); err != nil {
		return nil, 0, 0, fmt.Errorf("not a GTFS-RT FeedMessage: %w", err)
	}
	return raw, msg.GetHeader().GetTimestamp(), len(msg.GetEntity()), nil
}

func sleepUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err()
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}
