package layer

import (
	"path/filepath"
	"strings"
	"testing"
)

func fixture() *Table {
	t := NewTable([]string{"b3", "b1", "b2", "b4"})
	jobs := t.Col("JOBS")
	copy(jobs, []float64{1000, 0, 5, 20}) // b1 b2 b3 b4 after sorting
	pop := t.Col("POP")
	copy(pop, []float64{10, 20, 30, 40})
	return t
}

var meta = Entry{Phase: "4a", Field: "JOBS", Reason: "test lump", Source: "fixture", Confidence: "med"}

func TestLedgerReconciles(t *testing.T) {
	raw := fixture()
	tab := raw.Clone()
	l := &Ledger{RunID: "r1"}
	if err := l.Move(tab, "b1", map[string]float64{"b2": 300, "b3": 200, "b1": 100}, meta); err != nil {
		t.Fatal(err)
	}
	add := meta
	add.Phase, add.Block, add.Delta, add.Reason = "5d", "b4", 75, "excluded agency"
	if err := l.Adjust(tab, add); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(raw, tab, l.Entries); err != nil {
		t.Fatal(err)
	}
	if got := tab.Get("b1", "JOBS"); got != 500 {
		t.Errorf("lump left with %g, want 500 (100 stays as central office)", got)
	}
	if err := Conservation(l.Entries); err != nil {
		t.Error(err)
	}

	// A change made behind the ledger's back must be caught.
	tab.Col("POP")[0]++
	if err := Reconcile(raw, tab, l.Entries); err == nil {
		t.Error("reconcile missed an unledgered change")
	}

	// Round trip through the CSV keeps reconciliation.
	tab.Col("POP")[0]--
	p := filepath.Join(t.TempDir(), "ledger.csv")
	if err := l.WriteCSV(p); err != nil {
		t.Fatal(err)
	}
	back, err := ReadLedger(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(raw, tab, back); err != nil {
		t.Error(err)
	}
}

func TestMoveIsAllOrNothing(t *testing.T) {
	tab := fixture()
	l := &Ledger{}
	// b1 holds 1000; taking 1200 would make it negative.
	err := l.Move(tab, "b1", map[string]float64{"b2": 700, "b3": 500}, meta)
	if err == nil {
		t.Fatal("move beyond the lump succeeded")
	}
	if tab.Get("b1", "JOBS") != 1000 || tab.Get("b2", "JOBS") != 0 || tab.Get("b3", "JOBS") != 5 || len(l.Entries) != 0 {
		t.Errorf("failed move left changes behind: b1=%g b2=%g entries=%d", tab.Get("b1", "JOBS"), tab.Get("b2", "JOBS"), len(l.Entries))
	}
	if err := l.Move(tab, "b1", map[string]float64{"nope": 1}, meta); err == nil {
		t.Error("move to an unknown block succeeded")
	}
	if len(l.Entries) != 0 || tab.Get("b1", "JOBS") != 1000 {
		t.Error("move to an unknown block left changes behind")
	}
}

func TestConservationCatchesUnbalancedMove(t *testing.T) {
	es := []Entry{
		{Block: "a", Phase: "4a", Field: "JOBS", Delta: -10, Reason: MovePrefix + "x"},
		{Block: "b", Phase: "4a", Field: "JOBS", Delta: 9, Reason: MovePrefix + "x"},
	}
	if err := Conservation(es); err == nil || !strings.Contains(err.Error(), "nets -1") {
		t.Errorf("got %v", err)
	}
}

func TestAdjustRejectsBadConfidence(t *testing.T) {
	e := meta
	e.Block, e.Delta, e.Confidence = "b1", 1, "maybe"
	if err := (&Ledger{}).Adjust(fixture(), e); err == nil {
		t.Error("confidence \"maybe\" accepted")
	}
}
