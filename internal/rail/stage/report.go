package stage

import (
	"fmt"
	"io"
	"math"
	"strings"
	"text/tabwriter"
)

// Summary is a plan's headline numbers.
type Summary struct {
	PairYears  float64  `json:"pair_years"`
	Baseline   float64  `json:"baseline"` // today's network kept as is, same years (0 if unknown)
	Spent      float64  `json:"spent_musd"`
	Opened     int      `json:"opened"`
	Unfinished []string `json:"unfinished,omitempty"`
}

// Summarize scores a plan against today's network (today may be nil).
func (pl *Planner) Summarize(p Plan, today func(year int) float64) Summary {
	s := Summary{PairYears: p.Value, Spent: pl.Spent(p.Steps)}
	for _, st := range p.Steps {
		if math.IsInf(st.Open, 1) {
			s.Unfinished = append(s.Unfinished, st.Project)
		} else {
			s.Opened++
		}
	}
	if today != nil {
		for k := range pl.P.Years {
			s.Baseline += today(pl.P.StartYear+k) / math.Pow(1+pl.P.Discount, float64(k))
		}
	}
	return s
}

// Subtitle is a chart's one-line summary.
func (s Summary) Subtitle(pl *Planner) string {
	out := fmt.Sprintf("%.0f bn pair-years", s.PairYears/1e9)
	if s.Baseline > 0 {
		out += fmt.Sprintf(" (%+.1f%% over today's network)", 100*(s.PairYears/s.Baseline-1))
	}
	out += fmt.Sprintf(" · $%.1f bn built · %d of %d projects open by %d", s.Spent/1000, s.Opened, s.Opened+len(s.Unfinished), pl.P.StartYear+pl.P.Years)
	return out
}

// Report prints the plans as tables.
func (pl *Planner) Report(w io.Writer, plans []Plan, today func(year int) float64) {
	P := pl.P
	teams := "one team"
	if P.Teams > 1 {
		teams = fmt.Sprintf("%d teams", P.Teams)
	}
	fmt.Fprintf(w, "Staging from %d over %d years: %.2f km (%.1f mi) of track a year, %s, %.1f years of design per project",
		P.StartYear, P.Years, P.KmPerYear, P.KmPerYear/1.609344, teams, P.DesignYears)
	if P.DesignShare > 0 {
		fmt.Fprintf(w, " (%.0f%% of its cost, paid when design starts)", 100*P.DesignShare)
	}
	fmt.Fprintln(w, ".")
	var km, tot float64
	for i, p := range pl.Projects {
		km += p.Km
		tot += pl.Cost[i]
	}
	fmt.Fprintf(w, "The plan is %.0f km (%.0f mi), %.1f years of track at this rate", km, km/1.609344, km/P.KmPerYear)
	if b := P.Budget; b != nil {
		fmt.Fprintf(w, "; it costs $%.1f bn against $%.1f bn every %.0f years ($%.2f bn a year), %.0f years of budget", tot/1000, b.PerCycle/1000, b.CycleYears, b.PerCycle/1000/b.CycleYears, tot/b.PerCycle*b.CycleYears)
		if b.Note != "" {
			fmt.Fprintf(w, ". %s", strings.TrimSuffix(b.Note, "."))
		}
	}
	fmt.Fprint(w, ".\n")
	yr := func(t float64) int { return P.StartYear + int(math.Floor(t+1e-9)) }
	for k, p := range plans {
		sum := pl.Summarize(p, today)
		fmt.Fprintf(w, "\nPlan %d: %s\n", k+1, sum.Subtitle(pl))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(tw, "  #\tteam\tproject\tkm\tcost\tdesign\tbuilt\topens\tpaused for money\tpairs added that year\t")
		for i, s := range p.Steps {
			team := "-"
			if s.Team >= 0 {
				team = string(rune('A' + s.Team))
			}
			design, built, opens, wait, gain := "", "", "", "", ""
			if !math.IsInf(s.DesignStart, 1) && s.DesignEnd > s.DesignStart {
				design = fmt.Sprintf("%d–%d", yr(s.DesignStart), yr(math.Max(s.DesignEnd-1e-6, s.DesignStart)))
			}
			switch {
			case math.IsInf(s.BuildStart, 1):
				built = "not started"
			case s.Km == 0 && s.Open == s.BuildStart:
				built = "no track"
			case math.IsInf(s.Open, 1):
				built = fmt.Sprintf("%d–", yr(s.BuildStart))
			default:
				built = fmt.Sprintf("%d–%d", yr(s.BuildStart), yr(math.Max(s.Open-1e-6, s.BuildStart)))
			}
			if math.IsInf(s.Open, 1) {
				opens = fmt.Sprintf("after %d", P.StartYear+P.Years)
			} else {
				opens = fmt.Sprint(P.StartYear + int(math.Ceil(s.Open-1e-6)))
				gain = fmt.Sprintf("%+.1f bn", s.Gain/1e9)
			}
			if s.Waited > 0.05 {
				wait = fmt.Sprintf("%.1f yr", s.Waited)
			}
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%.1f\t$%.1f bn\t%s\t%s\t%s\t%s\t%s\t\n", i+1, team, s.Project, s.Km, s.Cost/1000, design, built, opens, wait, gain)
		}
		tw.Flush()
	}
	if len(plans) > 1 {
		var heads []string
		for _, p := range plans {
			var h []string
			for _, s := range p.Steps[:min(3, len(p.Steps))] {
				h = append(h, s.Project)
			}
			heads = append(heads, strings.Join(h, " → "))
		}
		fmt.Fprintf(w, "\nOpening sequences: %s.\n", strings.Join(heads, "; "))
	}
}
