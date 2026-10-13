package rt

import (
	"iter"

	gtfsrt "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

// Position is one vehicle report, flattened out of a FeedMessage.
type Position struct {
	VehicleID   string
	TripID      string
	RouteID     string
	DirectionID int // -1 when the feed omits it
	StartDate   string
	Lon, Lat    float64
	Bearing     float32
	Speed       float32 // m/s as reported; often absent (0) and never trusted for analysis
	Timestamp   int64   // vehicle report time, unix seconds; falls back to the header's
}

// unmarshal tolerates missing proto2 required fields. The default decoder rejects the
// whole message if any one entity lacks, say, a latitude, which would turn one malformed
// bus into a lost snapshot for every other bus.
func unmarshal(raw []byte, msg *gtfsrt.FeedMessage) error {
	return proto.UnmarshalOptions{AllowPartial: true}.Unmarshal(raw, msg)
}

// Positions decodes one archived snapshot. Entities without a position or a trip are
// dropped: a bus with no trip assignment is deadheading or in a garage and has no shape
// to be matched against.
func Positions(raw []byte) ([]Position, error) {
	var msg gtfsrt.FeedMessage
	if err := unmarshal(raw, &msg); err != nil {
		return nil, err
	}
	hdrTS := int64(msg.GetHeader().GetTimestamp())
	out := make([]Position, 0, len(msg.GetEntity()))
	for _, e := range msg.GetEntity() {
		v := e.GetVehicle()
		if v == nil || v.GetPosition() == nil || v.GetTrip().GetTripId() == "" {
			continue
		}
		pos, trip := v.GetPosition(), v.GetTrip()
		dir := -1
		if trip.DirectionId != nil {
			dir = int(trip.GetDirectionId())
		}
		ts := int64(v.GetTimestamp())
		if ts == 0 {
			ts = hdrTS
		}
		vid := v.GetVehicle().GetId()
		if vid == "" {
			vid = e.GetId()
		}
		out = append(out, Position{
			VehicleID:   vid,
			TripID:      trip.GetTripId(),
			RouteID:     trip.GetRouteId(),
			DirectionID: dir,
			StartDate:   trip.GetStartDate(),
			Lon:         float64(pos.GetLongitude()),
			Lat:         float64(pos.GetLatitude()),
			Bearing:     pos.GetBearing(),
			Speed:       pos.GetSpeed(),
			Timestamp:   ts,
		})
	}
	return out, nil
}

// Replay yields every distinct vehicle report archived for the given days, de-duplicated
// on (vehicle, report timestamp). The feed is refreshed more often than buses report, so
// most raw positions are repeats; counting them would weight slow-reporting buses and
// fabricate zero-speed intervals between identical pings.
func Replay(dir, feed string, days []string, keep func(*Position) bool) iter.Seq2[Position, error] {
	return func(yield func(Position, error) bool) {
		type key struct {
			v  string
			ts int64
		}
		for _, day := range days {
			seen := map[key]struct{}{}
			for raw, err := range ReadDay(dir, feed, day) {
				if err != nil {
					if !yield(Position{}, err) {
						return
					}
					continue
				}
				ps, err := Positions(raw)
				if err != nil {
					if !yield(Position{}, err) {
						return
					}
					continue
				}
				for i := range ps {
					if keep != nil && !keep(&ps[i]) {
						continue
					}
					k := key{ps[i].VehicleID, ps[i].Timestamp}
					if _, dup := seen[k]; dup {
						continue
					}
					seen[k] = struct{}{}
					if !yield(ps[i], nil) {
						return
					}
				}
			}
		}
	}
}
