package stage

// Costs are unit construction costs, millions, by construction type.
type Costs struct {
	PerKm      map[string]float64 `json:"per_km"`
	PerStation map[string]float64 `json:"per_station"`
	Note       string             `json:"note,omitempty"`
}

// Build is one piece of what a project takes to build.
type Build struct {
	Type     string  `json:"type"`
	Km       float64 `json:"km,omitempty"`
	Stations int     `json:"stations,omitempty"`
	Note     string  `json:"note,omitempty"`
}

// Cost of a build list, millions; ok=false if a type is not priced.
func (c *Costs) Cost(bs []Build) (float64, bool) {
	var m float64
	for _, b := range bs {
		k, okK := c.PerKm[b.Type]
		st, okS := c.PerStation[b.Type]
		if (b.Km > 0 && !okK) || (b.Stations > 0 && !okS) {
			return 0, false
		}
		m += b.Km*k + float64(b.Stations)*st
	}
	return m, true
}
