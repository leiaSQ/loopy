package census

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
)

func TestApplyLayerSplitsWholePeople(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "final.csv")
	points := filepath.Join(dir, "points.csv")
	os.WriteFile(final, []byte("block_geoid,POP,JOBS,STUDENTS\nA,10.4,7,3\nB,5,0,0\n"), 0o644)
	// A's residents split 1:1:0 over two buildings; jobs all on a third.
	os.WriteFile(points, []byte("block_geoid,building,lon,lat,pop_weight,jobs_weight,POP,JOBS\n"+
		"A,w1,-77,38.9,0.5,0,5.2,0\nA,w2,-77.001,38.9,0.5,0,5.2,0\nA,w3,-77.002,38.9,0,1,0,7\n"), 0o644)
	bs := []Block{{GEOID: "A", Pt: geo.ToUTM(-77.01, 38.9)}, {GEOID: "B"}, {GEOID: "C", Pop: 9}}
	n, err := ApplyLayer(bs, final, points)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	a := bs[0]
	if a.Pop != 10 || a.Jobs != 7 || a.Stud != 3 {
		t.Fatalf("A: %d %d %d", a.Pop, a.Jobs, a.Stud)
	}
	var pop, jobs, stud int
	for _, p := range a.Points() {
		pop += p.Pop
		jobs += p.Jobs
		stud += p.Stud
	}
	if pop != 10 || jobs != 7 || stud != 3 {
		t.Errorf("A's points carry %d %d %d, the block 10 7 3", pop, jobs, stud)
	}
	if len(bs[1].Sub) != 0 || bs[1].Pop != 5 || bs[2].Pop != 9 {
		t.Errorf("B or C changed wrongly: %+v %+v", bs[1], bs[2])
	}
}
