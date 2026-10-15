package rail

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
)

// Result is one scenario evaluated.
type Result struct {
	Build []Build // what the variant's missing part would take to build
	Net   *Net
	T     *Times
	C     *Catch
	From  string // for a variant, the scenario it was made from
	// Pairs[i] is Σ residents(s) × jobs(t) over station pairs s≠t whose door-to-door
	// time (walk in, ride, walk out) is within Thresholds[i].
	Pairs []float64
	// OneSeat is the share of the headline pairs that need no transfer.
	OneSeat  float64
	Stations int
	p        Params
}

// Door is the door-to-door time from residents around s to jobs around t at their
// mean access and egress, s. Pair counts use the full distributions instead.
func (r *Result) Door(s, t int) float64 {
	return r.C.Acc[s] + r.T.Sec[s][t] + r.C.Egr[t]
}

func Evaluate(n *Net, p Params, sh *Sheds) *Result {
	nst := len(n.Used)
	r := &Result{Net: n, T: n.Route(p, nst), C: sh.Assign(n.Used, p.WalkSpeed), p: p}
	for s := range nst {
		if n.Used[s] {
			r.Stations++
		}
	}
	r.Pairs, r.OneSeat = sh.Zones(p.WalkSpeed).Pairs(n, r.T, p.Thresholds, p.Headline)
	return r
}

func (r *Result) headline() float64 { return r.Pairs[slices.Index(r.p.Thresholds, r.p.Headline)] }

// JobsWithin is the jobs a resident around s reaches within the headline time, on
// average over the station's residents.
func (r *Result) JobsWithin(s int) float64 {
	if r.C.Pop[s] == 0 {
		return 0
	}
	var pairs float64
	for t := range r.T.Sec[s] {
		if t != s && r.C.Jobs[t] > 0 && !math.IsInf(r.T.Sec[s][t], 1) {
			pairs += r.C.PairsWithin(s, t, r.T.Sec[s][t], r.p.Headline)
		}
	}
	return pairs / r.C.Pop[s]
}

// Report writes the comparison. results[0] is the base (today); variants compare
// against the scenario they were made from as well.
func Report(w io.Writer, reg *Registry, results []*Result, notes []string) {
	p := results[0].p
	base := results[0]
	byName := map[string]*Result{}
	for _, r := range results {
		byName[r.Net.Name] = r
	}
	fmt.Fprintf(w, "Station pairs: residents near one station × jobs near another, door to door (walk %.0f m max at %.1f m/s, half-headway wait, %.0f min per transfer).\n",
		p.Walk, p.WalkSpeed, p.TransferPenalty)
	if f := p.Feeder; f != nil {
		fmt.Fprintf(w, "Feeder buses: one ride (Metrobus and the local operators) to a stop within %.0f m of the station, half the peak headway to wait, %.0f min bus-to-rail transfer, %.0f min door to station at most.\n",
			f.StopReach, f.Penalty, f.MaxAccess)
	}
	fmt.Fprintln(w)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	hdr := "scenario\tstations\tresidents\tjobs\t"
	if p.Feeder != nil {
		hdr += "by bus\t"
	}
	for _, th := range p.Thresholds {
		hdr += fmt.Sprintf("≤%.0f min\t", th)
	}
	fmt.Fprintln(tw, hdr+fmt.Sprintf("jobs/resident ≤%.0f\tone-seat\t", p.Headline))
	for _, r := range results {
		line := fmt.Sprintf("%s\t%d\t%s\t%s\t", r.Net.Name, r.Stations, thousands(r.C.PopServed), thousands(r.C.JobsServed))
		if p.Feeder != nil {
			line += fmt.Sprintf("%.0f%%\t", 100*(r.C.PopBus+r.C.JobsBus)/(r.C.PopServed+r.C.JobsServed))
		}
		for _, v := range r.Pairs {
			line += fmt.Sprintf("%.2f bn\t", v/1e9)
		}
		perRes := 0.0
		if r.C.PopServed > 0 {
			perRes = r.headline() / r.C.PopServed
		}
		fmt.Fprintln(tw, line+fmt.Sprintf("%s\t%.0f%%\t", thousands(perRes), 100*r.OneSeat))
	}
	tw.Flush()
	fmt.Fprintf(w, "\nbn = billions of resident-job pairs. jobs/resident is the average a served resident reaches within %.0f min.", p.Headline)
	if p.Feeder != nil {
		fmt.Fprint(w, " by bus: share of residents + jobs whose quickest way to their station is a feeder bus.")
	}
	fmt.Fprintln(w)

	// Gains against today, and against the parent for variants.
	fmt.Fprintf(w, "\nChange in pairs within %.0f min:\n", p.Headline)
	for _, r := range results[1:] {
		d := r.headline() - base.headline()
		fmt.Fprintf(w, "  %-28s %+7.2f bn vs %s (%+.0f%%)", r.Net.Name, d/1e9, base.Net.Name, 100*d/base.headline())
		if par := byName[r.From]; par != nil {
			dp := par.headline() - r.headline()
			fmt.Fprintf(w, "; its parent %s has %+.2f bn more, %.1f%% of the parent's gain over %s", par.Net.Name, dp/1e9, 100*dp/(par.headline()-base.headline()), base.Net.Name)
		}
		fmt.Fprintln(w)
		if r.Net.Note != "" {
			fmt.Fprintf(w, "  %-28s %s\n", "", r.Net.Note)
		}
		if par := byName[r.From]; par != nil {
			if d := tphChanges(par.Net, r.Net); d != "" {
				fmt.Fprintf(w, "  %-28s trains an hour: %s\n", "", d)
			}
		}
	}

	if p.Costs != nil {
		valueForMoney(w, results, byName, base)
	}
	if len(results) > 2 {
		fmt.Fprintf(w, "\nWhat each variant's missing part does to trips possible either way (by the parent's residents × jobs × minutes saved):\n")
	}
	for _, r := range results[1:] {
		if par := byName[r.From]; par != nil {
			partGains(w, reg, r, par)
		}
	}
	for _, r := range results[1:] {
		if r.From != "" {
			continue
		}
		fmt.Fprintf(w, "\n%s against %s\n", r.Net.Name, base.Net.Name)
		speedups(w, reg, base, r)
		newPairs(w, reg, base, r)
		pricing(w, r)
		frequencies(w, r)
	}
	if len(notes) > 0 {
		fmt.Fprintln(w, "\nNotes:")
		for _, n := range notes {
			fmt.Fprintf(w, "- %s\n", n)
		}
	}
}

// speedups: pairs both networks serve, weighted by today's people, ranked by the
// resident-job-minutes the plan saves.
func speedups(w io.Writer, reg *Registry, base, r *Result) {
	type pair struct {
		s, t          int
		before, after float64
		w             float64
	}
	var ps []pair
	var sw, swd float64
	for s := range base.T.Sec {
		if base.C.Pop[s] == 0 || !r.Net.Used[s] {
			continue
		}
		for t := range base.T.Sec[s] {
			if s == t || base.C.Jobs[t] == 0 || !r.Net.Used[t] {
				continue
			}
			b, a := base.T.Sec[s][t], r.T.Sec[s][t]
			if math.IsInf(b, 1) || math.IsInf(a, 1) {
				continue
			}
			wt := base.C.Pop[s] * base.C.Jobs[t]
			sw += wt
			swd += wt * (a - b)
			ps = append(ps, pair{s, t, b, a, wt})
		}
	}
	if sw > 0 {
		fmt.Fprintf(w, "  Today's station pairs (weighted by today's catchments): station-to-station time %+.1f min on average.\n", swd/sw/60)
	}
	// Pairs are symmetric in time; rank each unordered pair once by both directions.
	agg := map[[2]int]*pair{}
	for _, p := range ps {
		k := [2]int{min(p.s, p.t), max(p.s, p.t)}
		if q := agg[k]; q != nil {
			q.w += p.w
		} else {
			c := p
			agg[k] = &c
		}
	}
	list := make([]*pair, 0, len(agg))
	for _, p := range agg {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].w*(list[i].before-list[i].after) > list[j].w*(list[j].before-list[j].after)
	})
	fmt.Fprintln(w, "  Biggest time savings, by today's residents × jobs × minutes saved (both directions):")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range list[:min(15, len(list))] {
		if p.before-p.after <= 30 {
			break
		}
		fmt.Fprintf(tw, "    %s – %s\t%.0f → %.0f min\t%d → %d transfers\t\n", reg.St[p.s].Name, reg.St[p.t].Name,
			p.before/60, p.after/60, base.T.Transfers[p.s][p.t], r.T.Transfers[p.s][p.t])
	}
	tw.Flush()
	var worse []*pair
	for _, p := range list {
		if p.after-p.before > 60 {
			worse = append(worse, p)
		}
	}
	sort.Slice(worse, func(i, j int) bool {
		return worse[i].w*(worse[i].after-worse[i].before) > worse[j].w*(worse[j].after-worse[j].before)
	})
	if len(worse) > 0 {
		fmt.Fprintln(w, "  Biggest losses (deinterlining breaks some one-seat rides):")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, p := range worse[:min(10, len(worse))] {
			fmt.Fprintf(tw, "    %s – %s\t%.0f → %.0f min\t%d → %d transfers\t\n", reg.St[p.s].Name, reg.St[p.t].Name,
				p.before/60, p.after/60, base.T.Transfers[p.s][p.t], r.T.Transfers[p.s][p.t])
		}
		tw.Flush()
	}
}

// newPairs: the plan's new stations, by the headline pairs they add.
func newPairs(w io.Writer, reg *Registry, base, r *Result) {
	type st struct {
		id        int
		pairs     float64
		pop, jobs float64
	}
	var list []st
	for s := range r.Net.Used {
		if !r.Net.Used[s] || base.Net.Used[s] {
			continue
		}
		var pairs float64
		for t := range r.Net.Used {
			if t == s {
				continue
			}
			if ride := r.T.Sec[s][t]; !math.IsInf(ride, 1) {
				pairs += r.C.PairsWithin(s, t, ride, r.p.Headline) + r.C.PairsWithin(t, s, r.T.Sec[t][s], r.p.Headline)
			}
		}
		list = append(list, st{s, pairs, r.C.Pop[s], r.C.Jobs[s]})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].pairs > list[j].pairs })
	fmt.Fprintf(w, "  New stations (%d), by pairs within %.0f min to or from them (catchments overlap old stations', so these do not add up to the total):\n", len(list), r.p.Headline)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "    station\tkind\tresidents\tjobs\tpairs\t")
	for _, x := range list {
		fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\t%.3f bn\t\n", reg.St[x.id].Name, reg.St[x.id].Kind, thousands(x.pop), thousands(x.jobs), x.pairs/1e9)
	}
	tw.Flush()
}

// pricing says how the scenario's new legs were timed, so a straight-line guess is
// visible.
func pricing(w io.Writer, r *Result) {
	var straight []string
	n := map[string]int{}
	for _, sv := range r.Net.Svcs[:len(r.Net.Svcs)-r.Net.Common] {
		for i, h := range sv.How {
			n[h]++
			if h == "straight" {
				j := (i + 1) % len(sv.Stops)
				straight = append(straight, fmt.Sprintf("%s: %s – %s", sv.Name, sv.Stops[i].Name, sv.Stops[j].Name))
			}
		}
	}
	fmt.Fprintf(w, "  Legs timed from today's timetable %d, along a drawn line %d, straight line × detour %d.\n", n["timetable"], n["drawn"], n["straight"])
	if len(straight) > 0 {
		fmt.Fprintf(w, "  Straight-line legs: %s\n", strings.Join(straight, "; "))
	}
}

// frequencies lists what params.capacity let each service run, and why no more.
func frequencies(w io.Writer, r *Result) {
	svcs := r.Net.Svcs[:len(r.Net.Svcs)-r.Net.Common]
	if len(svcs) == 0 || svcs[0].TPH == 0 {
		return
	}
	fmt.Fprintln(w, "  Trains an hour each way, as many as the track allows:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, sv := range svcs {
		fmt.Fprintf(tw, "    %s\t%s tph\tevery %.1f min\t%s\t\n", sv.Name, tph(sv.TPH), 60/sv.TPH, sv.Limit)
	}
	tw.Flush()
}

func tph(v float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}

// tphChanges: services whose trains an hour differ between two networks.
func tphChanges(a, b *Net) string {
	was := map[string]float64{}
	for _, sv := range a.Svcs[:len(a.Svcs)-a.Common] {
		was[sv.Name] = sv.TPH
	}
	var out []string
	for _, sv := range b.Svcs[:len(b.Svcs)-b.Common] {
		if v, ok := was[sv.Name]; ok && sv.TPH > 0 && math.Abs(v-sv.TPH) > 0.01 {
			out = append(out, fmt.Sprintf("%s %s → %s", sv.Name, tph(v), tph(sv.TPH)))
		}
	}
	return strings.Join(out, ", ")
}

// WriteStations writes one row per station: catchment and headline jobs reached in
// every scenario.
func WriteStations(path string, reg *Registry, results []*Result) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	cw := csv.NewWriter(f)
	hdr := []string{"station", "kind"}
	for _, r := range results {
		n := r.Net.Name
		hdr = append(hdr, n+" open", n+" residents", n+" jobs", n+" jobs reached")
	}
	cw.Write(hdr)
	for _, s := range reg.St {
		row := []string{s.Name, s.Kind}
		open := false
		for _, r := range results {
			if !r.Net.Used[s.ID] {
				row = append(row, "", "", "", "")
				continue
			}
			open = true
			row = append(row, "1", fmt.Sprintf("%.0f", r.C.Pop[s.ID]), fmt.Sprintf("%.0f", r.C.Jobs[s.ID]), fmt.Sprintf("%.0f", r.JobsWithin(s.ID)))
		}
		if open {
			cw.Write(row)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func thousands(v float64) string {
	s := fmt.Sprintf("%.0f", v)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 && c != '-' && s[i-1] != '-' {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// Pair prints one station pair's time and transfers in every scenario, both ways.
func Pair(w io.Writer, reg *Registry, results []*Result, a, b string) error {
	sa, sb := reg.Find(a), reg.Find(b)
	if sa == nil || sb == nil {
		return fmt.Errorf("no station named %q or %q (loopy rail stations lists them)", a, b)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "scenario\t%s → %s\t\t%s → %s\t\tdoor to door\t\n", sa.Name, sb.Name, sb.Name, sa.Name)
	for _, r := range results {
		row := r.Net.Name + "\t"
		for _, d := range [][2]int{{sa.ID, sb.ID}, {sb.ID, sa.ID}} {
			t := r.T.Sec[d[0]][d[1]]
			if math.IsInf(t, 1) {
				row += "not served\t\t"
				continue
			}
			row += fmt.Sprintf("%.1f min\t%d transfers\t", t/60, r.T.Transfers[d[0]][d[1]])
		}
		if !math.IsInf(r.T.Sec[sa.ID][sb.ID], 1) {
			row += fmt.Sprintf("%.1f min\t", r.Door(sa.ID, sb.ID)/60)
		}
		fmt.Fprintln(tw, row)
	}
	return tw.Flush()
}

// partGains: what the part a variant leaves out does to trips both can make: the
// station pairs its parent serves faster, weighted by the parent's catchments.
func partGains(w io.Writer, reg *Registry, v, par *Result) {
	type pg struct {
		s, t          int
		before, after float64
		score         float64
	}
	agg := map[[2]int]*pg{}
	for s := range par.T.Sec {
		if par.C.Pop[s] == 0 {
			continue
		}
		for t := range par.T.Sec[s] {
			a := par.T.Sec[s][t]
			if s == t || par.C.Jobs[t] == 0 || math.IsInf(a, 1) {
				continue
			}
			b := v.T.Sec[s][t]
			saved := b - a
			if math.IsInf(b, 1) || saved <= 60 {
				continue // new connections are the new stations' story; see -csv
			}
			k := [2]int{min(s, t), max(s, t)}
			if agg[k] == nil {
				agg[k] = &pg{s: s, t: t, before: b, after: a}
			}
			agg[k].score += par.C.Pop[s] * par.C.Jobs[t] * saved
		}
	}
	list := make([]*pg, 0, len(agg))
	for _, p := range agg {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].score > list[j].score })
	fmt.Fprintf(w, "  %s:\n", strings.TrimPrefix(v.Net.Name, par.Net.Name+" "))
	if len(list) == 0 {
		fmt.Fprintln(w, "    none faster: its value is in its new stations")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range list[:min(4, len(list))] {
		fmt.Fprintf(tw, "    %s – %s\t%.0f → %.0f min\t\n", reg.St[p.s].Name, reg.St[p.t].Name, p.before/60, p.after/60)
	}
	tw.Flush()
}

// valueForMoney ranks the parts variants leave out by pairs gained per billion
// dollars of construction, at every threshold.
func valueForMoney(w io.Writer, results []*Result, byName map[string]*Result, base *Result) {
	p := results[0].p
	type row struct {
		name  string
		cost  float64
		delta []float64
	}
	var rows []row
	for _, r := range results {
		par := byName[r.From]
		if par == nil || len(r.Build) == 0 {
			continue
		}
		c, ok := p.Costs.Cost(r.Build)
		if !ok {
			fmt.Fprintf(w, "\n(%s: a build type has no unit cost in params.costs)\n", r.Net.Name)
			continue
		}
		d := make([]float64, len(p.Thresholds))
		for i := range d {
			d[i] = par.Pairs[i] - r.Pairs[i]
		}
		rows = append(rows, row{strings.TrimPrefix(r.Net.Name, par.Net.Name+" without "), c, d})
	}
	if len(rows) == 0 {
		return
	}
	hi := slices.Index(p.Thresholds, p.Headline)
	sort.SliceStable(rows, func(i, j int) bool {
		return perBn(rows[i].delta[hi], rows[i].cost) > perBn(rows[j].delta[hi], rows[j].cost)
	})
	fmt.Fprintf(w, "\nValue for money: pairs each part adds, per $1 bn of construction (unit costs in params.costs%s):\n", map[bool]string{true: "; " + p.Costs.Note, false: ""}[p.Costs.Note != ""])
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	hdr := "  part\tcost\t"
	for _, th := range p.Thresholds {
		hdr += fmt.Sprintf("≤%.0f min per $bn\t", th)
	}
	fmt.Fprintln(tw, hdr)
	for _, r := range rows {
		line := fmt.Sprintf("  %s\t$%.1f bn\t", r.name, r.cost/1000)
		for _, d := range r.delta {
			if r.cost == 0 {
				line += "no capital\t"
				continue
			}
			line += fmt.Sprintf("%.1f bn\t", perBn(d, r.cost))
		}
		fmt.Fprintln(tw, line)
	}
	tw.Flush()
}

func perBn(pairs, costM float64) float64 {
	if costM == 0 {
		return math.Inf(1)
	}
	return pairs / 1e9 / (costM / 1000)
}
