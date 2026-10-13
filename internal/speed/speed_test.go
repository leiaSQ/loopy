package speed

import (
	"math"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/rt"
)

// A synthetic out-and-back loop pattern at a real DC location, and a bus that drives it
// at 10 m/s except for a 60 s dwell at m=500, pinging every 8 s.
func setup(t *testing.T) (*gtfs.Pattern, []rt.Position) {
	t.Helper()
	o := geo.ToUTM(-77.0, 38.9)
	pts := []geo.XY{{X: o.X, Y: o.Y}, {X: o.X + 1000, Y: o.Y}, {X: o.X + 1000, Y: o.Y + 200},
		{X: o.X + 500, Y: o.Y + 200}, {X: o.X + 500, Y: o.Y}, {X: o.X, Y: o.Y}}
	pat := &gtfs.Pattern{Key: "k", RouteID: "R", Shape: geo.NewLine(pts)}

	start := time.Date(2026, 10, 13, 8, 0, 0, 0, rt.Local).Unix() // a Tuesday, am peak
	var ps []rt.Position
	add := func(ts int64, m float64) {
		p := pat.Shape.At(m)
		lon, lat := geo.FromUTM(geo.XY{X: p.X, Y: p.Y + 3}) // 3 m of GPS offset
		ps = append(ps, rt.Position{VehicleID: "v", TripID: "T", StartDate: "20261013", Lon: lon, Lat: lat, Timestamp: ts})
	}
	// 30 s of layover at the start, which must be trimmed.
	for ts := int64(0); ts < 30; ts += 8 {
		add(start+ts, 0)
	}
	ts, m := int64(30), 0.0
	for m < pat.Shape.Length() {
		add(start+ts, m)
		ts += 8
		if m < 500 && m+80 >= 500 {
			// Arrive at 500, dwell 60 s, carry on.
			arrive := ts - 8 + int64((500-m)/10)
			add(start+arrive, 500)
			add(start+arrive+60, 500)
			ts = arrive + 60 + 8
			m = 580
			continue
		}
		m += 80
	}
	add(start+ts, pat.Shape.Length())
	return pat, ps
}

func TestMatchAndBin(t *testing.T) {
	pat, ps := setup(t)
	r := &Run{Pattern: pat, TripID: "T", Service: serviceDay("20261013", 0)}
	match(r, ps)
	if r.Rejected != 0 {
		t.Errorf("%d pings rejected", r.Rejected)
	}
	if r.Pts[0].M != 0 || r.Pts[1].M == 0 {
		t.Errorf("layover not trimmed: %v", r.Pts[:3])
	}
	// The return pass along y=0 (m in 1900..2400) must not be matched to the outbound one.
	if last := r.Pts[len(r.Pts)-1].M; math.Abs(last-pat.Shape.Length()) > 1 {
		t.Errorf("run ends at m=%.0f, want %.0f", last, pat.Shape.Length())
	}
	for i := 1; i < len(r.Pts); i++ {
		if r.Pts[i].M < r.Pts[i-1].M {
			t.Fatalf("measure went backwards at %d", i)
		}
	}

	profs := Bin([]*Run{r}, 30, config.DefaultPeriods)
	if len(profs) != 1 {
		t.Fatalf("%d profiles", len(profs))
	}
	am := 0 // DefaultPeriods[0] is "am"
	p := profs[0]
	// Free-running bins read 10 m/s; the dwell bin (480..510, holding m=500) reads far
	// slower because 60 s were spent in it.
	if s := p.Bins[5][am]; s.N != 1 || math.Abs(s.P50-10) > 0.01 {
		t.Errorf("bin 5 %+v, want 10 m/s", s)
	}
	if s := p.Bins[16][am]; s.N != 1 || s.P50 > 1 {
		t.Errorf("dwell bin %+v, want under 1 m/s", s)
	}
	if s := p.Bins[70][am]; s.N != 1 || math.Abs(s.P50-10) > 0.01 {
		t.Errorf("return-pass bin %+v, want 10 m/s", s)
	}

	// TimeAt across the dwell: the bus passes m=400 before and m=600 after it.
	t400, ok1 := r.TimeAt(400)
	t600, ok2 := r.TimeAt(600)
	if !ok1 || !ok2 || math.Abs((t600-t400)-80) > 1 {
		t.Errorf("400->600 took %.1f s, want 80 (20 driving + 60 dwell)", t600-t400)
	}
}
