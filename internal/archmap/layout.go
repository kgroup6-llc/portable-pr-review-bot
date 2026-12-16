package archmap

// NodeW and NodeH are a node's box on the map, in map units.
const NodeW, NodeH = 120, 46

// Layout sizes for maps that come without positions.
const (
	cellW, cellH = 150, 76 // a node's slot in its zone
	zonePad      = 22      // around the nodes, inside a zone
	zoneHead     = 34      // room for the zone's name
	zoneGap      = 40      // between zones
	rowWidth     = 1500    // zones wrap onto a new row past this
	perRow       = 3       // nodes across a zone
)

// layout gives a position to what has none. A map whose zones all have a size keeps every position it has, and only
// nodes left at 0,0 are placed in a grid inside their zone. A map with an unsized zone is laid out from scratch: its
// zones in rows, each just big enough for its nodes in a grid of three across. Nested zones are then drawn side by
// side, which is plain but always readable.
func (m *Map) layout() {
	sized := true
	for _, z := range m.Zones {
		if z.W == 0 || z.H == 0 {
			sized = false
			break
		}
	}
	count := map[string]int{}
	for _, n := range m.Nodes {
		count[n.Zone]++
	}
	if !sized {
		x, y, rowH := 0, 0, 0
		for i := range m.Zones {
			z := &m.Zones[i]
			n := count[z.ID]
			cols := min(max(n, 1), perRow)
			rows := max((n+perRow-1)/perRow, 1)
			z.W, z.H = cols*cellW+2*zonePad, rows*cellH+zoneHead+zonePad
			if x > 0 && x+z.W > rowWidth {
				x, y, rowH = 0, y+rowH+zoneGap, 0
			}
			z.X, z.Y = x, y
			x += z.W + zoneGap
			rowH = max(rowH, z.H)
		}
	}
	at := map[string]int{} // the next free slot in each zone
	for i := range m.Nodes {
		n := &m.Nodes[i]
		if sized && (n.X != 0 || n.Y != 0) {
			continue
		}
		z := m.zone(n.Zone)
		k := at[n.Zone]
		at[n.Zone]++
		n.X = z.X + zonePad + (k%perRow)*cellW + cellW/2
		n.Y = z.Y + zoneHead + (k/perRow)*cellH + cellH/2
	}
}

func (m *Map) zone(id string) *Zone {
	for i := range m.Zones {
		if m.Zones[i].ID == id {
			return &m.Zones[i]
		}
	}
	return &Zone{}
}
