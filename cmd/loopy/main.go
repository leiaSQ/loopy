// Command loopy records WMATA bus GTFS-RT and draws speed and loop-deviation maps.
// `loopy -h` is the guided tour.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"syscall"
	"time"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/rt"
)

// command is one subcommand. commands() builds fresh FlagSets on every call, so the
// help test can enumerate every flag without running anything.
type command struct {
	name string
	fs   *flag.FlagSet
	run  func(ctx context.Context, args []string) error
}

// common are the flags every subcommand takes (help topic "common").
type common struct {
	data   string
	config string
}

func (c *common) define(fs *flag.FlagSet) {
	fs.StringVar(&c.data, "data", "data", "directory holding the RT archive, static GTFS and downloaded layers")
	fs.StringVar(&c.config, "config", "loopy.json", "config file with route groups, loops and periods (optional until you need them)")
}

func (c *common) load() (*config.Config, error) { return config.Load(c.config) }

func commands() []*command {
	return []*command{initCmd(), pollCmd(), archiveCmd(), fetchCmd(), layerCmd(), routesCmd(), speedCmd(), mapCmd(), loopCmd(), accessCmd(), divertCmd(), shedCmd(), circuityCmd(), railCmd(), ridershipCmd()}
}

func main() {
	log.SetFlags(log.LstdFlags)
	log.SetPrefix("loopy: ")
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	if len(args) == 0 || isHelp(args[0]) || args[0] == "help" {
		topic := ""
		if len(args) > 1 {
			topic = args[1]
			for _, a := range args[2:] {
				topic += " " + a
			}
		}
		if !printHelp(stdout, topic) {
			return 2
		}
		return 0
	}

	cmds := commands()
	i := slices.IndexFunc(cmds, func(c *command) bool { return c.name == args[0] })
	if i < 0 {
		fmt.Fprintf(os.Stderr, "loopy: unknown command %q; `loopy -h` lists them\n", args[0])
		return 2
	}
	c := cmds[i]
	// `loopy poll -h` shows the poll topic page, not the bare flag dump.
	c.fs.Usage = func() { printHelp(os.Stderr, c.name) }
	if err := c.fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := c.run(ctx, c.fs.Args()); err != nil {
		log.Print(err)
		return 1
	}
	return 0
}

func isHelp(s string) bool { return s == "-h" || s == "-help" || s == "--help" }

func apiKey() (string, error) {
	k := os.Getenv("WMATA_API_KEY")
	if k == "" {
		return "", errors.New("WMATA_API_KEY is not set (get a key at developer.wmata.com)")
	}
	return k, nil
}

// ---------------------------------------------------------------------------- init

func initCmd() *command {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	return &command{name: "init", fs: fs, run: func(ctx context.Context, args []string) error {
		f, err := os.OpenFile(cm.config, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.WriteString(f, config.Example); err != nil {
			return err
		}
		log.Printf("wrote %s", cm.config)
		return nil
	}}
}

// ---------------------------------------------------------------------------- poll

var feeds = map[string]string{"vp": rt.BusVehiclePositionsURL, "tu": rt.BusTripUpdatesURL}

func pollCmd() *command {
	fs := flag.NewFlagSet("poll", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	interval := fs.Duration("interval", 5*time.Second, "time between polls")
	feed := fs.String("feed", "vp", "which feed: vp (vehicle positions) | tu (trip updates). Also the archive subdirectory name")
	url := fs.String("url", "", "override the feed URL (default: WMATA's bus feed for -feed)")
	maxBack := fs.Duration("max-backoff", 2*time.Minute, "longest wait between retries after consecutive failures")
	stats := fs.Duration("stats", 10*time.Minute, "how often to log counters (0 = never)")
	return &command{name: "poll", fs: fs, run: func(ctx context.Context, args []string) error {
		key, err := apiKey()
		if err != nil {
			return err
		}
		u := *url
		if u == "" {
			if u = feeds[*feed]; u == "" {
				return fmt.Errorf("-feed %q: want vp or tu", *feed)
			}
		}
		if *interval < time.Second {
			return fmt.Errorf("-interval %s is below 1s; that is a quota problem, not a resolution gain", *interval)
		}
		log.Printf("polling %s every %s into %s", u, *interval, filepath.Join(cm.data, "rt", *feed))
		p := &rt.Poller{
			URL: u, APIKey: key, Interval: *interval, MaxBack: *maxBack, StatsLog: *stats,
			Out: rt.NewWriter(filepath.Join(cm.data, "rt"), *feed),
			Log: log.Default(),
		}
		return p.Run(ctx)
	}}
}

// ------------------------------------------------------------------------- archive

func archiveCmd() *command {
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	feed := fs.String("feed", "vp", "archive subdirectory (the -feed given to poll)")
	day := fs.String("day", "", "decode this day (YYYY-MM-DD) and report its contents")
	return &command{name: "archive", fs: fs, run: func(ctx context.Context, args []string) error {
		dir := filepath.Join(cm.data, "rt")
		if *day != "" {
			return archiveDay(dir, *feed, *day)
		}
		days, err := rt.Days(dir, *feed)
		if err != nil {
			return err
		}
		fmt.Printf("%-12s %6s %10s\n", "day", "files", "MB")
		for _, d := range days {
			files, _ := filepath.Glob(filepath.Join(dir, *feed, d, "*.zst"))
			var size int64
			for _, f := range files {
				if st, err := os.Stat(f); err == nil {
					size += st.Size()
				}
			}
			fmt.Printf("%-12s %6d %10.1f\n", d, len(files), float64(size)/1e6)
		}
		return nil
	}}
}

func archiveDay(dir, feed, day string) error {
	var snaps, bad int
	for _, err := range rt.ReadDay(dir, feed, day) {
		if err != nil {
			bad++
			log.Print(err)
			continue
		}
		snaps++
	}
	vehicles := map[string]int64{}
	routes := map[string]bool{}
	var gaps []int64
	var reports int
	for p, err := range rt.Replay(dir, feed, []string{day}, nil) {
		if err != nil {
			continue // already reported above
		}
		reports++
		routes[p.RouteID] = true
		if last, ok := vehicles[p.VehicleID]; ok && p.Timestamp > last && p.Timestamp-last < 300 {
			gaps = append(gaps, p.Timestamp-last)
		}
		vehicles[p.VehicleID] = p.Timestamp
	}
	fmt.Printf("day %s\n  snapshots        %d (%d damaged)\n  vehicle reports  %d distinct\n  vehicles         %d\n  routes           %d\n",
		day, snaps, bad, reports, len(vehicles), len(routes))
	if len(gaps) > 0 {
		sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
		fmt.Printf("  report gap       median %ds, p90 %ds (per bus, gaps under 5 min)\n",
			gaps[len(gaps)/2], gaps[len(gaps)*9/10])
	}
	return nil
}

// --------------------------------------------------------------------------- fetch

func fetchCmd() *command {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	url := fs.String("url", "", "gtfs: override the download URL. Without a key, the Mobility Database mirror works: https://files.mobilitydatabase.org/mdb-1846/latest.zip")
	force := fs.Bool("force", false, "osm, census, layer: download again even if the files are present")
	rate := fs.Int("rate", 300, "osm, census, layer: bandwidth cap in KB/s (0 = none). The default leaves room for a running poller; interrupted downloads resume")
	lc := layerConfigFlag(fs)
	return &command{name: "fetch", fs: fs, run: func(ctx context.Context, args []string) error {
		if len(args) != 1 {
			return errors.New("usage: loopy fetch [flags] gtfs|osm|census|rail|layer")
		}
		switch args[0] {
		case "osm":
			return osm.Fetch(ctx, cm.data, *force, *rate*1000, log.Printf)
		case "census":
			return census.Fetch(ctx, cm.data, *force, *rate*1000, log.Printf)
		case "layer":
			return runLayer(ctx, cm.data, *lc, "layer/inputs", 2, *rate, *force)
		case "rail":
			key, err := apiKey()
			if err != nil {
				return err
			}
			p, err := gtfs.FetchRail(ctx, cm.data, gtfs.RailStaticURL, key)
			if err == nil {
				log.Printf("wrote %s", p)
			}
			return err
		case "gtfs":
			u := *url
			key, err := apiKey()
			if u == "" {
				if err != nil {
					return err
				}
				u = gtfs.BusStaticURL
			}
			path, fresh, err := gtfs.Fetch(ctx, cm.data, u, key, time.Now())
			if err != nil {
				return err
			}
			if fresh {
				log.Printf("new static GTFS: %s", path)
			} else {
				log.Printf("unchanged since %s", path)
			}
			return nil
		default:
			return fmt.Errorf("fetch %q: want gtfs, osm, census, rail or layer", args[0])
		}
	}}
}
