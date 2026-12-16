// Package archmap holds architecture maps: for a repository, the zones (an account, a region, a network, a cluster)
// that hold its components, the arrows between components, and path rules that send each file a PR changes to the
// part of the map it touches. A map is your own description of your own systems, so it lives in its own SQLite file
// on your computer (see DB), never in a repository.
package archmap

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Map is the architecture of one repository.
type Map struct {
	Repo  string `json:"repo"`           // owner/name: only this repo's PRs land on the map
	Name  string `json:"name,omitempty"` // what the page calls it ("" = the repo)
	Zones []Zone `json:"zones"`
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	Rules []Rule `json:"rules"` // the first rule that matches a path wins

	labels map[string]string // area id → label
	kinds  map[string]string // area id → "zone" | "node"
	zoneOf map[string]string // node id → zone id
	parent map[string]string // zone id → parent zone id
}

// Zone is a frame on the map. X and Y are its top left corner, W and H its size; all zero lets the map lay it out.
type Zone struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Kind   string `json:"kind,omitempty"`   // account, region, vpc, subnet, cluster, group, ext, …: how it is drawn
	Parent string `json:"parent,omitempty"` // the zone it sits in ("" = none)
	X      int    `json:"x"`
	Y      int    `json:"y"`
	W      int    `json:"w"`
	H      int    `json:"h"`
}

// Node is one component. X and Y are its centre (zero lets the map place it in its zone).
type Node struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Sub         string `json:"sub,omitempty"` // a second line: what it is, its engine, its size
	Zone        string `json:"zone"`
	Kind        string `json:"kind,omitempty"`        // service, database, queue, bucket, …
	Criticality string `json:"criticality,omitempty"` // "", low, medium, high or critical
	Owner       string `json:"owner,omitempty"`       // who to ask
	Notes       string `json:"notes,omitempty"`
	Links       []Link `json:"links,omitempty"` // runbooks, dashboards: http(s) only
	X           int    `json:"x"`
	Y           int    `json:"y"`
}

// Link is a labelled http(s) address on a component.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Edge is an arrow from one component to another.
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

// Rule sends the changed paths that match Path (a regular expression, RE2 syntax) to Areas.
type Rule struct {
	Path  string   `json:"path"`
	Areas []string `json:"areas"`

	re *regexp.Regexp
}

// Area is a node or zone that a PR touches, with the changed files that led there.
type Area struct {
	ID, Label   string
	Kind        string // "node" or "zone"
	Criticality string // the node's ("" for a zone)
	Files       []string
}

// Limits keep an imported map to a size the page draws and the store keeps without trouble.
const (
	MaxZones  = 500
	MaxNodes  = 2000
	MaxEdges  = 5000
	MaxRules  = 2000
	maxText   = 200 // a label, sub, owner, kind
	maxNotes  = 2000
	maxPath   = 500 // a rule's pattern
	maxCoord  = 100000
	maxLinks  = 10
	maxAreaID = 100
)

var (
	idRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)
	repoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	crits  = []string{"", "low", "medium", "high", "critical"}
)

// Prepare checks the map and readies it for use: ids are unique and well formed, every reference points at
// something, rules compile, text and numbers stay in bounds, and zones and nodes without a position get one. It
// says what is wrong in words someone fixing the file can act on.
func (m *Map) Prepare() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !repoRe.MatchString(m.Repo) {
		bad("repo %q: must be owner/name", clip(m.Repo))
	}
	if len(m.Zones) > MaxZones || len(m.Nodes) > MaxNodes || len(m.Edges) > MaxEdges || len(m.Rules) > MaxRules {
		bad("too big: at most %d zones, %d nodes, %d edges and %d rules", MaxZones, MaxNodes, MaxEdges, MaxRules)
		return errors.Join(errs...)
	}
	text := func(what, s string, n int) {
		if utf8.RuneCountInString(s) > n {
			bad("%s: longer than %d characters", what, n)
		}
	}
	text("name", m.Name, maxText)
	m.labels, m.kinds, m.zoneOf, m.parent = map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	id := func(what, v string) bool {
		if len(v) > maxAreaID || !idRe.MatchString(v) {
			bad("%s id %q: letters, digits and . _ : / - only, at most %d", what, clip(v), maxAreaID)
			return false
		}
		if _, dup := m.labels[v]; dup {
			bad("id %q is used twice", v)
			return false
		}
		return true
	}
	coord := func(what string, vs ...int) {
		for _, v := range vs {
			if v < -maxCoord || v > maxCoord {
				bad("%s: a position or size outside ±%d", what, maxCoord)
				return
			}
		}
	}
	for _, z := range m.Zones {
		if id("zone", z.ID) {
			m.labels[z.ID], m.kinds[z.ID] = z.Label, "zone"
		}
		text("zone "+z.ID+" label", z.Label, maxText)
		text("zone "+z.ID+" kind", z.Kind, 40)
		coord("zone "+z.ID, z.X, z.Y, z.W, z.H)
		if z.W < 0 || z.H < 0 {
			bad("zone %s: a negative size", z.ID)
		}
	}
	for _, z := range m.Zones {
		if z.Parent == "" {
			continue
		}
		if m.kinds[z.Parent] != "zone" {
			bad("zone %s: parent %q is not a zone", z.ID, clip(z.Parent))
			continue
		}
		m.parent[z.ID] = z.Parent
	}
	for _, z := range m.Zones { // a parent chain that loops would hang the layout and the lookups
		seen := map[string]bool{}
		for p := z.ID; p != ""; p = m.parent[p] {
			if seen[p] {
				bad("zone %s: its parents loop", z.ID)
				break
			}
			seen[p] = true
		}
	}
	for i := range m.Nodes {
		n := &m.Nodes[i]
		if id("node", n.ID) {
			m.labels[n.ID], m.kinds[n.ID] = n.Label, "node"
		}
		if m.kinds[n.Zone] != "zone" {
			bad("node %s: zone %q is not a zone", n.ID, clip(n.Zone))
		}
		m.zoneOf[n.ID] = n.Zone
		for _, f := range [][2]string{{"label", n.Label}, {"sub", n.Sub}, {"kind", n.Kind}, {"owner", n.Owner}} {
			text("node "+n.ID+" "+f[0], f[1], maxText)
		}
		text("node "+n.ID+" notes", n.Notes, maxNotes)
		n.Criticality = strings.ToLower(n.Criticality)
		if !slices.Contains(crits, n.Criticality) {
			bad("node %s: criticality %q is not low, medium, high or critical", n.ID, clip(n.Criticality))
		}
		if len(n.Links) > maxLinks {
			bad("node %s: more than %d links", n.ID, maxLinks)
		}
		for _, l := range n.Links {
			u, err := url.Parse(l.URL)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				bad("node %s: link %q is not an http(s) address", n.ID, clip(l.URL))
			}
			text("node "+n.ID+" link label", l.Label, maxText)
		}
		coord("node "+n.ID, n.X, n.Y)
	}
	for _, e := range m.Edges {
		if m.kinds[e.From] != "node" || m.kinds[e.To] != "node" {
			bad("edge %s → %s: both ends must be nodes", clip(e.From), clip(e.To))
		}
		text("edge label", e.Label, maxText)
	}
	for i := range m.Rules {
		r := &m.Rules[i]
		if len(r.Path) > maxPath {
			bad("rule %d: the pattern is longer than %d characters", i+1, maxPath)
			continue
		}
		var err error
		if r.re, err = regexp.Compile(r.Path); err != nil {
			bad("rule %d (%s): %v", i+1, clip(r.Path), err)
		}
		if len(r.Areas) == 0 {
			bad("rule %d (%s): no areas", i+1, clip(r.Path))
		}
		for _, a := range r.Areas {
			if _, ok := m.labels[a]; !ok {
				bad("rule %d (%s): no zone or node %q", i+1, clip(r.Path), clip(a))
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	m.layout()
	return nil
}

// Title is what the page calls the map.
func (m *Map) Title() string {
	if m.Name != "" {
		return m.Name
	}
	return m.Repo
}

// Label is an area's label ("" if there is no such area).
func (m *Map) Label(id string) string { return m.labels[id] }

// Areas returns the areas the changed files touch, in the order of the files. A file the first matching rule sends
// to several areas counts for each.
func (m *Map) Areas(files []string) []Area {
	var areas []Area
	for _, f := range files {
		i := slices.IndexFunc(m.Rules, func(r Rule) bool { return r.re != nil && r.re.MatchString(f) })
		if i < 0 {
			continue
		}
		for _, id := range m.Rules[i].Areas {
			j := slices.IndexFunc(areas, func(a Area) bool { return a.ID == id })
			if j < 0 {
				a := Area{ID: id, Label: m.labels[id], Kind: m.kinds[id]}
				if a.Kind == "node" {
					a.Criticality = m.node(id).Criticality
				}
				areas = append(areas, a)
				j = len(areas) - 1
			}
			areas[j].Files = append(areas[j].Files, f)
		}
	}
	return areas
}

// Coverage splits the changed files into those a rule sends somewhere and those no rule matches.
func (m *Map) Coverage(files []string) (matched, unmatched []string) {
	for _, f := range files {
		if slices.ContainsFunc(m.Rules, func(r Rule) bool { return r.re != nil && r.re.MatchString(f) }) {
			matched = append(matched, f)
		} else {
			unmatched = append(unmatched, f)
		}
	}
	return matched, unmatched
}

// Downstream follows the map's arrows forward from what the areas touch, up to two steps: the components a change
// there can reach. A zone touches every node in it and in the zones inside it. The touched nodes themselves are left
// out.
func (m *Map) Downstream(areas []Area) []Node {
	touched := map[string]bool{}
	for _, a := range areas {
		if a.Kind == "node" {
			touched[a.ID] = true
			continue
		}
		for _, n := range m.Nodes {
			if m.within(n.Zone, a.ID) {
				touched[n.ID] = true
			}
		}
	}
	next := map[string][]string{}
	for _, e := range m.Edges {
		next[e.From] = append(next[e.From], e.To)
	}
	seen, frontier := map[string]bool{}, []string{}
	for id := range touched {
		frontier = append(frontier, id)
	}
	slices.Sort(frontier)
	var out []Node
	for depth := 0; depth < 2 && len(frontier) > 0; depth++ {
		var more []string
		for _, id := range frontier {
			for _, to := range next[id] {
				if touched[to] || seen[to] {
					continue
				}
				seen[to] = true
				out = append(out, *m.node(to))
				more = append(more, to)
			}
		}
		frontier = more
	}
	return out
}

// within reports whether zone z is zone outer or sits inside it.
func (m *Map) within(z, outer string) bool {
	for p := z; p != ""; p = m.parent[p] {
		if p == outer {
			return true
		}
	}
	return false
}

func (m *Map) node(id string) *Node {
	for i := range m.Nodes {
		if m.Nodes[i].ID == id {
			return &m.Nodes[i]
		}
	}
	return &Node{ID: id}
}

// Path is an area's place on the map, outermost zone first: "Production › Payments VPC › Capture service".
func (m *Map) Path(id string) string {
	var parts []string
	z := id
	if m.kinds[id] == "node" {
		parts = append(parts, m.labels[id])
		z = m.zoneOf[id]
	}
	for ; z != ""; z = m.parent[z] {
		parts = append(parts, m.labels[z])
	}
	slices.Reverse(parts)
	return strings.Join(parts, " › ")
}

// Landing says where a PR's changed files land, for the reviewers: each area with its files, what lies downstream
// and how many files no rule covers. "" when nothing lands on the map.
func (m *Map) Landing(files []string) string {
	areas := m.Areas(files)
	if len(areas) == 0 {
		return ""
	}
	var b strings.Builder
	const maxAreas, maxFiles = 12, 6
	for i, a := range areas {
		if i == maxAreas {
			fmt.Fprintf(&b, "- … and %d more areas\n", len(areas)-maxAreas)
			break
		}
		crit := ""
		if a.Criticality == "high" || a.Criticality == "critical" {
			crit = " [" + a.Criticality + "]"
		}
		fs := a.Files
		more := ""
		if len(fs) > maxFiles {
			fs, more = fs[:maxFiles], fmt.Sprintf(" (+%d more)", len(a.Files)-maxFiles)
		}
		fmt.Fprintf(&b, "- %s%s: %s%s\n", m.Path(a.ID), crit, strings.Join(fs, ", "), more)
	}
	if down := m.Downstream(areas); len(down) > 0 {
		names := make([]string, 0, len(down))
		for _, n := range down {
			names = append(names, n.Label)
		}
		fmt.Fprintf(&b, "Downstream along the map's arrows: %s\n", strings.Join(names, ", "))
	}
	if _, off := m.Coverage(files); len(off) > 0 {
		fmt.Fprintf(&b, "Not on the map: %d of %d changed files\n", len(off), len(files))
	}
	return strings.TrimRight(b.String(), "\n")
}

func clip(s string) string {
	if utf8.RuneCountInString(s) <= 60 {
		return s
	}
	return string([]rune(s)[:60]) + "…"
}
