package osm

import "testing"

func TestMergePlaces(t *testing.T) {
	got := mergePlaces([]Place{
		{"w1", "MedStar Washington Hospital Center", Hospital, -77.0149, 38.9292},
		{"w2", "Children's National Hospital", Hospital, -77.0147, 38.9271},
		{"n3", "", Hospital, -77.0146, 38.9272},
		{"n4", "Children's National Hospital", Hospital, -77.0140, 38.9275},
		{"w5", "", Grocery, -77.0149, 38.9292},
		{"n6", "Giant", Grocery, -77.0149, 38.9293},
		{"n7", "Aldi", Grocery, -77.0149, 38.9302},
	})
	if len(got) != 4 || got[2].Name != "Giant" {
		t.Errorf("got %d places: %+v", len(got), got)
	}
}
