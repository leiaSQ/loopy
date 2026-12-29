package main

import (
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/access"
	"github.com/leiaSQ/loopy/internal/geo"
)

func TestFindPin(t *testing.T) {
	places := []access.Dest{{Name: "Bladensburg High", Pt: geo.XY{X: 1}}, {Name: "Bladensburg Elementary", Pt: geo.XY{X: 2}},
		{Name: "ELIZABETH SETON HIGH SCHOOL", Pt: geo.XY{X: 3}}, {Name: "High", Pt: geo.XY{X: 4}}, {}}
	for _, c := range []struct {
		in, name string
		x        float64
	}{
		{"bladensburg high", "Bladensburg High", 1}, {"seton", "Elizabeth Seton High School", 3}, {"high", "High", 4},
	} {
		if p, err := findPin(c.in, places); err != nil || p.name != c.name || p.at.X != c.x {
			t.Errorf("%q: %+v, %v", c.in, p, err)
		}
	}
	for _, bad := range []string{"bladensburg", "nowhere", "38.9464,-76.9114"} {
		if p, err := findPin(bad, places); err == nil {
			t.Errorf("%q gave %+v, want an error", bad, p)
		}
	}
	if p, err := findPin("-76.9114, 38.9464", places); err != nil || p.at != geo.ToUTM(-76.9114, 38.9464) {
		t.Errorf("lon,lat: %+v, %v", p, err)
	}
}

func TestParseWindow(t *testing.T) {
	if w, err := parseWindow("14:30-16:05", time.Time{}); err != nil || w.From != 52200 || w.To != 57900 {
		t.Errorf("%+v, %v", w, err)
	}
	for _, bad := range []string{"", "16:00-14:00", "14-16", "14:70-16:00"} {
		if _, err := parseWindow(bad, time.Time{}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
