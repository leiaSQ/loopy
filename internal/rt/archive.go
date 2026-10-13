// Package rt collects and replays WMATA GTFS-Realtime feeds.
//
// The raw protobuf snapshots are the archive's only content: nothing is decoded,
// filtered or summarized on the way in. Every derived number (speeds, loop times) is
// recomputed from the archive, so a matching bug fixed next month re-applies to data
// collected today.
package rt

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Service-local time. WMATA's schedule, periods and file names are all in it.
var Local = mustLoad("America/New_York")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// Writer appends snapshots to <dir>/<feed>/<YYYY-MM-DD>/<session>.zst, where the date is
// the local calendar date of the snapshot and session is the time this writer opened the
// file.
//
// One file per session rather than one per day: a zstd frame left unterminated by a
// crash cannot be followed by another frame in the same file without the decoder reading
// the new frame's magic as a corrupt block. Separate files keep every crash local to its
// own tail, which the reader tolerates.
type Writer struct {
	dir, feed string

	day  string
	f    *os.File
	enc  *zstd.Encoder
	lenb [binary.MaxVarintLen64]byte
}

func NewWriter(dir, feed string) *Writer { return &Writer{dir: dir, feed: feed} }

// Write appends one snapshot, rotating files at local midnight. Each record is a
// uvarint length then the raw FeedMessage bytes. The encoder is flushed and the file
// synced on every write: at one snapshot per 5 s the cost is nothing, and a power cut
// loses at most the snapshot in flight.
func (w *Writer) Write(raw []byte, at time.Time) error {
	day := at.In(Local).Format(time.DateOnly)
	if day != w.day || w.f == nil {
		if err := w.Close(); err != nil {
			return err
		}
		if err := w.open(day, at); err != nil {
			return err
		}
	}
	n := binary.PutUvarint(w.lenb[:], uint64(len(raw)))
	if _, err := w.enc.Write(w.lenb[:n]); err != nil {
		return err
	}
	if _, err := w.enc.Write(raw); err != nil {
		return err
	}
	if err := w.enc.Flush(); err != nil {
		return err
	}
	return w.f.Sync()
}

func (w *Writer) open(day string, at time.Time) error {
	d := filepath.Join(w.dir, w.feed, day)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	name := filepath.Join(d, at.In(Local).Format("150405")+".zst")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	enc, err := zstd.NewWriter(f, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		f.Close()
		return err
	}
	w.f, w.enc, w.day = f, enc, day
	return nil
}

// Close terminates the current frame and file. Safe to call repeatedly.
func (w *Writer) Close() error {
	if w.f == nil {
		return nil
	}
	err := errors.Join(w.enc.Close(), w.f.Close())
	w.f, w.enc = nil, nil
	return err
}

// Days lists the dates that have archived snapshots for feed, ascending.
func Days(dir, feed string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(dir, feed))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if _, err := time.Parse(time.DateOnly, e.Name()); e.IsDir() && err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// ReadDay yields every archived snapshot for one local date, in session-file order.
//
// A truncated tail (a crash mid-write) ends that file quietly and moves on: losing one
// snapshot is expected and not worth failing a month-long replay over. Any other
// damage is yielded as an error, after which the file is abandoned and the next one
// read; the caller decides whether to stop.
func ReadDay(dir, feed, day string) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		files, err := filepath.Glob(filepath.Join(dir, feed, day, "*.zst"))
		if err != nil {
			yield(nil, err)
			return
		}
		sort.Strings(files)
		for _, name := range files {
			if !readFile(name, yield) {
				return
			}
		}
	}
}

func readFile(name string, yield func([]byte, error) bool) bool {
	f, err := os.Open(name)
	if err != nil {
		return yield(nil, err)
	}
	defer f.Close()
	dec, err := zstd.NewReader(f)
	if err != nil {
		return yield(nil, fmt.Errorf("%s: %w", name, err))
	}
	defer dec.Close()

	br := bufio.NewReaderSize(dec, 1<<20)
	for {
		n, err := binary.ReadUvarint(br)
		if err == io.EOF {
			return true
		}
		if err != nil {
			return truncated(name, err, yield)
		}
		if n > 64<<20 {
			return yield(nil, fmt.Errorf("%s: record length %d is not plausible; file is damaged", name, n))
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(br, buf); err != nil {
			return truncated(name, err, yield)
		}
		if !yield(buf, nil) {
			return false
		}
	}
}

// truncated swallows the end-of-data errors a crash leaves behind and reports the rest.
func truncated(name string, err error, yield func([]byte, error) bool) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	return yield(nil, fmt.Errorf("%s: %w", name, err))
}
