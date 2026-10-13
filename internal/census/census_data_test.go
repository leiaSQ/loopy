package census

import (
	"os"
	"strings"
	"testing"
)

// The 2020 Census counted 689,545 residents in DC. DC lies wholly inside the analysis
// area, so its blocks must add up to exactly that. Runs only when the files have been
// downloaded (loopy fetch census), since they are too large to commit.
func TestDCPopulationMatches2020Count(t *testing.T) {
	const data = "../../data"
	if _, err := os.Stat(data + "/census/tl_2020_11_tabblock20.zip"); err != nil {
		t.Skip("no Census download; run loopy fetch census")
	}
	jobs := map[string]int{}
	if err := readWAC(data+"/census/dc_wac_S000_JT00_2023.csv.gz", jobs); err != nil {
		t.Fatal(err)
	}
	bs, err := readBlocks(data+"/census/tl_2020_11_tabblock20.zip", jobs, nil)
	if err != nil {
		t.Fatal(err)
	}
	pop, nJobs := 0, 0
	for _, b := range bs {
		if strings.HasPrefix(b.GEOID, "11") {
			pop += b.Pop
			nJobs += b.Jobs
		}
	}
	if pop != 689545 {
		t.Errorf("DC blocks sum to %d residents, want 689545", pop)
	}
	wac := 0
	for g, n := range jobs {
		if strings.HasPrefix(g, "11") {
			wac += n
		}
	}
	// Every LODES job must land on a block that exists in the 2020 geography.
	if nJobs != wac {
		t.Errorf("%d of %d DC LODES jobs joined to a block", nJobs, wac)
	}
	t.Logf("DC: %d blocks, %d residents, %d jobs", len(bs), pop, nJobs)
}
