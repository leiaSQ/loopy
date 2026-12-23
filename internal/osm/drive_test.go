package osm

import (
	"testing"

	"github.com/paulmach/osm"
)

func tags(kv ...string) (t osm.Tags) {
	for i := 0; i < len(kv); i += 2 {
		t = append(t, osm.Tag{Key: kv[i], Value: kv[i+1]})
	}
	return t
}

func TestClassifyRoad(t *testing.T) {
	for _, c := range []struct {
		tags            osm.Tags
		ok              bool
		dir             int8
		highway, barred bool
	}{
		{tags("highway", "footway"), false, 0, false, false},
		{tags("highway", "primary"), true, 0, false, false},
		{tags("highway", "trunk", "oneway", "yes"), true, 1, false, false},
		{tags("highway", "motorway"), true, 1, true, false},
		{tags("highway", "motorway_link", "oneway", "-1"), true, -1, true, false},
		{tags("highway", "primary", "name", "Rock Creek and Potomac Parkway Northwest"), true, 0, true, false},
		{tags("highway", "secondary", "junction", "roundabout"), true, 1, false, false},
		{tags("highway", "residential", "access", "private"), true, 0, false, true},
		{tags("highway", "residential", "access", "no", "bus", "yes"), true, 0, false, false},
		{tags("highway", "residential", "bus", "no"), true, 0, false, true},
		{tags("highway", "service"), true, 0, false, true},
		{tags("highway", "service", "access", "private", "psv", "designated"), true, 0, false, false},
		{tags("highway", "busway", "oneway", "yes", "oneway:bus", "no"), true, 0, false, false},
	} {
		r, ok := classifyRoad(c.tags)
		if ok != c.ok || ok && (r.Dir != c.dir || r.Highway != c.highway || r.Barred != c.barred) {
			t.Errorf("%v: got %+v, %v", c.tags, r, ok)
		}
	}
}

func TestTurnOf(t *testing.T) {
	rel := func(kv ...string) *osm.Relation {
		return &osm.Relation{Tags: tags(append(kv, "type", "restriction")...), Members: osm.Members{
			{Type: osm.TypeWay, Ref: 1, Role: "from"}, {Type: osm.TypeNode, Ref: 2, Role: "via"}, {Type: osm.TypeWay, Ref: 3, Role: "to"}}}
	}
	if got, ok := turnOf(rel("restriction", "no_left_turn")); !ok || got != (Turn{1, 2, 3, false}) {
		t.Errorf("no left: %v %v", got, ok)
	}
	if got, ok := turnOf(rel("restriction", "only_straight_on")); !ok || !got.Only {
		t.Errorf("only: %v %v", got, ok)
	}
	for _, r := range []*osm.Relation{rel("restriction", "no_left_turn", "except", "bus;taxi"), rel("restriction", "no_right_turn_on_red"), rel()} {
		if got, ok := turnOf(r); ok {
			t.Errorf("%v: kept %v", r.Tags, got)
		}
	}
}
