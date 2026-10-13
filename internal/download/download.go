// Package download fetches large static inputs politely: resumable, and rate-capped so a
// half-gigabyte OSM extract does not starve the poller sharing the same connection.
// (Uncapped, the first OSM + TIGER downloads pushed feed requests past their timeout and
// cost minutes of 5-second snapshots that cannot be re-fetched.)
package download

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

// Get downloads url to dst. A dst.part left by an interrupted run is resumed with a
// Range request when the server supports it. rate caps throughput in bytes/s (0 = no
// cap). logf, when non-nil, gets a progress line every 30 s.
func Get(ctx context.Context, url, dst string, rate int, logf func(string, ...any)) error {
	part := dst + ".part"
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	flags := os.O_WRONLY | os.O_CREATE
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC // server ignored the Range; start over
		have = 0
	case http.StatusRequestedRangeNotSatisfiable:
		return os.Rename(part, dst) // the .part was already complete
	default:
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	total := have + resp.ContentLength

	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	var r io.Reader = resp.Body
	if rate > 0 {
		r = &limited{r: r, rate: rate, start: time.Now()}
	}
	pw := &progress{w: f, done: have, total: total, logf: logf, name: dst, last: time.Now()}
	_, err = io.Copy(pw, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%s (partial download kept; re-run to resume): %w", url, err)
	}
	return os.Rename(part, dst)
}

// limited sleeps as needed to keep the average rate since start at or below rate.
type limited struct {
	r     io.Reader
	rate  int
	start time.Time
	n     int64
}

func (l *limited) Read(p []byte) (int, error) {
	if len(p) > l.rate/4 {
		p = p[:max(1, l.rate/4)] // small reads keep the pacing smooth
	}
	n, err := l.r.Read(p)
	l.n += int64(n)
	want := time.Duration(float64(l.n) / float64(l.rate) * float64(time.Second))
	if ahead := want - time.Since(l.start); ahead > 0 {
		time.Sleep(ahead)
	}
	return n, err
}

type progress struct {
	w           io.Writer
	done, total int64
	logf        func(string, ...any)
	name        string
	last        time.Time
}

func (p *progress) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if p.logf != nil && time.Since(p.last) > 30*time.Second {
		p.last = time.Now()
		if p.total > 0 {
			p.logf("%s: %.0f / %.0f MB", p.name, float64(p.done)/1e6, float64(p.total)/1e6)
		}
	}
	return n, err
}
