package layer

import "testing"

func TestLargestRemainderSumsExactly(t *testing.T) {
	w := map[string]float64{"a": 1, "b": 1, "c": 1}
	got, err := largestRemainder(100, w)
	if err != nil {
		t.Fatal(err)
	}
	var s float64
	for _, v := range got {
		if v != float64(int(v)) {
			t.Errorf("non-integer share %g", v)
		}
		s += v
	}
	if s != 100 {
		t.Errorf("shares sum to %g, want 100", s)
	}
	// Deterministic tie-break: the extra job goes to the first key.
	if got["a"] != 34 || got["b"] != 33 || got["c"] != 33 {
		t.Errorf("got %v", got)
	}
	if _, err := largestRemainder(10.5, w); err == nil {
		t.Error("fractional total accepted")
	}
	if _, err := largestRemainder(5, map[string]float64{"a": 0}); err == nil {
		t.Error("all-zero weights accepted")
	}
	got, _ = largestRemainder(7, map[string]float64{"big": 1000, "tiny": 0.0001})
	if got["big"] != 7 || got["tiny"] != 0 {
		t.Errorf("got %v", got)
	}
}
