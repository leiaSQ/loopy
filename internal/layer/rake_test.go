package layer

import (
	"math"
	"testing"
)

func TestBracketInterpolates(t *testing.T) {
	ys := []int{2020, 2025, 2030}
	if lo, hi, w := bracket(ys, 2023); lo != 2020 || hi != 2025 || math.Abs(w-0.6) > 1e-12 {
		t.Errorf("2023: %d %d %g", lo, hi, w)
	}
	if lo, hi, w := bracket(ys, 2025); lo != 2025 || hi != 2025 || w != 0 {
		t.Errorf("2025: %d %d %g", lo, hi, w)
	}
	// Past the forecast: the last two years, extrapolating.
	if lo, hi, w := bracket(ys, 2032); lo != 2025 || hi != 2030 || w <= 1 {
		t.Errorf("2032: %d %d %g", lo, hi, w)
	}
}

func TestForecastYearsFromFields(t *testing.T) {
	ys, err := forecastYears(map[string]any{"EMP2025": 1, "EMP2020": 1, "POP2020": 1, "EMP": 1}, "EMP{year}")
	if err != nil || len(ys) != 2 || ys[0] != 2020 || ys[1] != 2025 {
		t.Errorf("got %v %v", ys, err)
	}
	if _, err := forecastYears(map[string]any{"JOBS2020": 1}, "EMP{year}"); err == nil {
		t.Error("a layer without the field was accepted")
	}
}

func TestAssignTAZByArea(t *testing.T) {
	// One block straddling two TAZs, 2/3 in the left one.
	b := &Base{T: NewTable([]string{"b"}), Geom: map[string]Polygon{"b": {square(0, 0, 3, true)}}, Pt: map[string][2]float64{"b": {0.5, 1.5}}}
	tazs := []*taz{{ID: "L", Geom: Polygon{square(-1, -1, 3, true)}}, {ID: "R", Geom: Polygon{square(2, -1, 3, true)}}}
	assign, second := assignTAZ(b, tazs)
	if assign["b"] != "L" || second["b"] < 0.25 || second["b"] > 0.45 {
		t.Errorf("assigned %q, second share %.2f", assign["b"], second["b"])
	}
}
