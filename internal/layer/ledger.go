package layer

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Entry is one row of the adjustment ledger: a change to one block's value in one field.
type Entry struct {
	Block      string
	Phase      string
	Field      string
	Delta      float64
	Reason     string
	Source     string
	SourceDate string
	Confidence string // high | med | low
	RunID      string
}

var ledgerHeader = []string{"block_geoid", "phase", "field", "delta", "reason", "source", "source_date", "confidence", "run_id"}

// MovePrefix marks reallocations: entries whose reason starts with it must net to zero
// per (phase, field, reason). Conservation checks it on the written ledger too.
const MovePrefix = "move: "

// Ledger records every change a stage makes. Adjust and Move are the only ways a stage
// should change a ledgered column after the raw table is built.
type Ledger struct {
	RunID   string
	Entries []Entry
}

func validConfidence(c string) bool { return c == "high" || c == "med" || c == "low" }

// Adjust applies e.Delta to e.Block's e.Field and records it. A change that would make
// the value negative is refused: it means the stage's inputs disagree with the table.
func (l *Ledger) Adjust(t *Table, e Entry) error {
	if e.Delta == 0 {
		return nil
	}
	if !validConfidence(e.Confidence) {
		return fmt.Errorf("ledger: confidence %q (block %s, %s): want high, med or low", e.Confidence, e.Block, e.Reason)
	}
	if e.Reason == "" || e.Source == "" || e.Phase == "" || e.Field == "" {
		return fmt.Errorf("ledger: block %s: phase, field, reason and source are all required", e.Block)
	}
	i, err := t.mustRow(e.Block)
	if err != nil {
		return fmt.Errorf("ledger: %w (%s)", err, e.Reason)
	}
	col := t.Col(e.Field)
	if v := col[i] + e.Delta; v < -1e-9 {
		return fmt.Errorf("ledger: %s %s would go to %g (%+g, %s)", e.Block, e.Field, v, e.Delta, e.Reason)
	}
	col[i] += e.Delta
	e.RunID = l.RunID
	l.Entries = append(l.Entries, e)
	return nil
}

// Move takes amount out of from's field and gives it to the blocks in to, which must sum
// to amount. It is all-or-nothing: on any error the table is left as it was.
func (l *Ledger) Move(t *Table, from string, to map[string]float64, e Entry) error {
	var total float64
	for _, v := range to {
		if v < 0 {
			return fmt.Errorf("ledger: move from %s (%s): negative share %g", from, e.Reason, v)
		}
		total += v
	}
	if total == 0 {
		return nil
	}
	if !strings.HasPrefix(e.Reason, MovePrefix) {
		e.Reason = MovePrefix + e.Reason
	}
	dsts := make([]string, 0, len(to))
	for b := range to {
		dsts = append(dsts, b)
	}
	sort.Strings(dsts) // deterministic ledger order
	moves := []Entry{withBlock(e, from, -total)}
	for _, b := range dsts {
		if b == from {
			moves[0].Delta += to[b] // staying put is not a move
			continue
		}
		moves = append(moves, withBlock(e, b, to[b]))
	}
	var net float64
	for _, m := range moves {
		net += m.Delta
	}
	if math.Abs(net) > 1e-6 {
		return fmt.Errorf("ledger: move from %s does not conserve (%+g)", from, net)
	}
	n := len(l.Entries)
	for _, m := range moves {
		if err := l.Adjust(t, m); err != nil {
			// Roll back what this move already applied.
			for _, done := range slices.Backward(l.Entries[n:]) {
				t.Col(done.Field)[t.index[done.Block]] -= done.Delta
			}
			l.Entries = l.Entries[:n]
			return err
		}
	}
	return nil
}

func withBlock(e Entry, block string, d float64) Entry {
	e.Block, e.Delta = block, d
	return e
}

// Reconcile checks final = raw + Σ deltas for every block and every column the ledger
// touches, and that columns the ledger never touches are unchanged.
func Reconcile(raw, final *Table, entries []Entry) error {
	if !slices.Equal(raw.IDs, final.IDs) {
		return errors.New("reconcile: raw and final tables have different blocks")
	}
	sum := map[string][]float64{}
	for _, e := range entries {
		i, ok := raw.index[e.Block]
		if !ok {
			return fmt.Errorf("reconcile: ledger names block %s, which is not in the table", e.Block)
		}
		if sum[e.Field] == nil {
			sum[e.Field] = make([]float64, len(raw.IDs))
		}
		sum[e.Field][i] += e.Delta
	}
	var errs []error
	for _, col := range final.Columns() {
		if !raw.Has(col) && sum[col] == nil {
			continue // derived after raw (e.g. PEOPLE_SERVED); not a ledgered field
		}
		f := final.cols[col]
		for i := range f {
			want := sum[col]
			d := 0.0
			if want != nil {
				d = want[i]
			}
			r := 0.0
			if raw.Has(col) {
				r = raw.cols[col][i]
			}
			if math.Abs(r+d-f[i]) > 1e-6 {
				errs = append(errs, fmt.Errorf("reconcile: %s %s: raw %g + ledger %g != final %g", raw.IDs[i], col, r, d, f[i]))
				if len(errs) >= 20 {
					return errors.Join(append(errs, errors.New("(stopping at 20)"))...)
				}
			}
		}
	}
	for col := range sum {
		if !final.Has(col) {
			errs = append(errs, fmt.Errorf("reconcile: ledger changes %s, which the final table lacks", col))
		}
	}
	return errors.Join(errs...)
}

// Conservation checks that every reallocation group nets to zero.
func Conservation(entries []Entry) error {
	type key struct{ phase, field, reason string }
	net := map[key]float64{}
	for _, e := range entries {
		if strings.HasPrefix(e.Reason, MovePrefix) {
			net[key{e.Phase, e.Field, e.Reason}] += e.Delta
		}
	}
	var errs []error
	for k, v := range net {
		if math.Abs(v) > 1e-6 {
			errs = append(errs, fmt.Errorf("conservation: phase %s %s %q nets %+g", k.phase, k.field, k.reason, v))
		}
	}
	return errors.Join(errs...)
}

func (l *Ledger) WriteCSV(path string) error {
	f, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write(ledgerHeader)
	for _, e := range l.Entries {
		_ = w.Write([]string{e.Block, e.Phase, e.Field, strconv.FormatFloat(e.Delta, 'f', -1, 64),
			e.Reason, e.Source, e.SourceDate, e.Confidence, e.RunID})
	}
	w.Flush()
	if err := errors.Join(w.Error(), f.Close()); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

func ReadLedger(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	hdr, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !slices.Equal(hdr, ledgerHeader) {
		return nil, fmt.Errorf("%s: header %v, want %v", path, hdr, ledgerHeader)
	}
	var out []Entry
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		d, err := strconv.ParseFloat(rec[3], 64)
		if err != nil {
			return nil, fmt.Errorf("%s: delta %q: %w", path, rec[3], err)
		}
		out = append(out, Entry{rec[0], rec[1], rec[2], d, rec[4], rec[5], rec[6], rec[7], rec[8]})
	}
}
