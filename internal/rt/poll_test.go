package rt

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A fake feed that repeats a header timestamp, fails once, and then revokes the key:
// the poller must archive only new snapshots, survive the 500, and stop on the 401.
func TestPollerDedupsRecoversAndStopsOnAuth(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api_key") != "k" {
			t.Errorf("api_key header %q", r.Header.Get("api_key"))
		}
		n := calls.Add(1)
		switch n {
		case 1, 2: // same header timestamp twice
			w.Write(snapshot(t, 100, veh("1", "T", 100, -77, 38.9)))
		case 3:
			http.Error(w, "boom", http.StatusInternalServerError)
		case 4:
			w.Write(snapshot(t, 110, veh("1", "T", 110, -77, 38.9)))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	p := &Poller{
		URL: srv.URL, APIKey: "k", Interval: 20 * time.Millisecond, MaxBack: 40 * time.Millisecond,
		Out: NewWriter(dir, "vp"), Log: log.New(io.Discard, "", 0),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Run(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("Run returned %v, want ErrAuth", err)
	}

	days, _ := Days(dir, "vp")
	n := 0
	for _, day := range days {
		for _, err := range ReadDay(dir, "vp", day) {
			if err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	if n != 2 {
		t.Errorf("archived %d snapshots, want 2 (the repeat skipped)", n)
	}
}
