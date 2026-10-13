package rt

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	gtfsrt "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

func snapshot(t *testing.T, hdrTS uint64, vehicles ...*gtfsrt.VehiclePosition) []byte {
	t.Helper()
	msg := &gtfsrt.FeedMessage{
		Header: &gtfsrt.FeedHeader{GtfsRealtimeVersion: proto.String("2.0"), Timestamp: proto.Uint64(hdrTS)},
	}
	for i, v := range vehicles {
		msg.Entity = append(msg.Entity, &gtfsrt.FeedEntity{Id: proto.String(string(rune('a' + i))), Vehicle: v})
	}
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func veh(id, trip string, ts uint64, lon, lat float32) *gtfsrt.VehiclePosition {
	return &gtfsrt.VehiclePosition{
		Vehicle:   &gtfsrt.VehicleDescriptor{Id: proto.String(id)},
		Trip:      &gtfsrt.TripDescriptor{TripId: proto.String(trip), RouteId: proto.String("C51"), DirectionId: proto.Uint32(1)},
		Position:  &gtfsrt.Position{Longitude: proto.Float32(lon), Latitude: proto.Float32(lat)},
		Timestamp: proto.Uint64(ts),
	}
}

func TestArchiveRoundTripAndDedup(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, Local)

	w := NewWriter(dir, "vp")
	// Two snapshots repeat bus 1's report at ts=100; bus 2 has no trip and is dropped.
	s1 := snapshot(t, 100, veh("1", "T1", 100, -77, 38.9), &gtfsrt.VehiclePosition{
		Vehicle: &gtfsrt.VehicleDescriptor{Id: proto.String("2")}, Position: &gtfsrt.Position{Longitude: proto.Float32(0), Latitude: proto.Float32(0)}})
	s2 := snapshot(t, 105, veh("1", "T1", 100, -77, 38.9))
	s3 := snapshot(t, 110, veh("1", "T1", 108, -77.001, 38.9))
	for i, s := range [][]byte{s1, s2, s3} {
		if err := w.Write(s, at.Add(time.Duration(i)*5*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	days, err := Days(dir, "vp")
	if err != nil || len(days) != 1 || days[0] != "2026-10-08" {
		t.Fatalf("days %v %v", days, err)
	}
	var got []Position
	for p, err := range Replay(dir, "vp", days, nil) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	if len(got) != 2 || got[0].Timestamp != 100 || got[1].Timestamp != 108 {
		t.Fatalf("replay gave %+v, want bus 1 at ts 100 and 108", got)
	}
	if got[0].DirectionID != 1 || got[0].RouteID != "C51" {
		t.Errorf("fields lost: %+v", got[0])
	}
}

// A crash leaves an unterminated frame mid-record. The reader must keep everything before
// it and not report an error.
func TestArchiveToleratesTruncatedTail(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, Local)
	w := NewWriter(dir, "vp")
	for i := range 3 {
		if err := w.Write(snapshot(t, uint64(100+i), veh("1", "T", uint64(100+i), -77, 38.9)), at); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate the crash: no Close, and lop bytes off the end.
	name := w.f.Name()
	w.f.Close()
	b, _ := os.ReadFile(name)
	if err := os.WriteFile(name, b[:len(b)-7], 0o644); err != nil {
		t.Fatal(err)
	}

	n := 0
	for _, err := range ReadDay(dir, "vp", "2026-10-08") {
		if err != nil {
			t.Fatalf("truncation surfaced as error: %v", err)
		}
		n++
	}
	if n < 2 {
		t.Errorf("recovered %d snapshots, want at least the 2 complete ones", n)
	}
	if fs, _ := filepath.Glob(filepath.Join(dir, "vp", "2026-10-08", "*.zst")); len(fs) != 1 {
		t.Errorf("files %v", fs)
	}
}
