package archmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// MaxFile is the largest map file Parse takes.
const MaxFile = 5 << 20

// Parse reads map files: one map ({"repo": …, "zones": …}), a list of them, or {"maps": [...]}. Keys match whatever
// their case ("ID" or "id"), an edge is {"from": …, "to": …} or a two-item list ["from", "to"], and fields it doesn't
// know are skipped, so maps written by other tools load as they are. Every map is checked (see Prepare) before it is
// returned.
func Parse(data []byte) ([]*Map, error) {
	if len(data) > MaxFile {
		return nil, fmt.Errorf("the file is over %d MB", MaxFile>>20)
	}
	data = bytes.TrimPrefix(bytes.TrimSpace(data), []byte("\xef\xbb\xbf"))
	if len(data) == 0 {
		return nil, errors.New("the file is empty")
	}
	var maps []*Map
	switch data[0] {
	case '[':
		if err := json.Unmarshal(data, &maps); err != nil {
			return nil, fmt.Errorf("not a list of maps: %w", err)
		}
	case '{':
		var wrap struct {
			Maps []*Map `json:"maps"`
		}
		if err := json.Unmarshal(data, &wrap); err != nil {
			return nil, fmt.Errorf("not a map file: %w", err)
		}
		if wrap.Maps != nil {
			maps = wrap.Maps
		} else {
			var m Map
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, fmt.Errorf("not a map file: %w", err)
			}
			maps = []*Map{&m}
		}
	default:
		return nil, errors.New("not JSON: a map file starts with { or [")
	}
	if len(maps) == 0 {
		return nil, errors.New("the file holds no map")
	}
	seen := map[string]bool{}
	for i, m := range maps {
		if m == nil {
			return nil, fmt.Errorf("map %d is empty", i+1)
		}
		if err := m.Prepare(); err != nil {
			return nil, fmt.Errorf("map %d (%s): %w", i+1, clip(m.Repo), err)
		}
		if seen[m.Repo] {
			return nil, fmt.Errorf("the file has two maps of %s", m.Repo)
		}
		seen[m.Repo] = true
	}
	return maps, nil
}

// UnmarshalJSON takes an edge as {"from": "a", "to": "b"} or as ["a", "b"].
func (e *Edge) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		var pair []string
		if err := json.Unmarshal(b, &pair); err != nil || len(pair) != 2 {
			return errors.New(`an edge as a list is ["from", "to"]`)
		}
		e.From, e.To = pair[0], pair[1]
		return nil
	}
	type plain Edge // without this method, so it can't recurse
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*e = Edge(p)
	return nil
}

// Export writes maps as a file Parse reads back: one map as itself, several as {"maps": [...]}.
func Export(maps []*Map) ([]byte, error) {
	if len(maps) == 1 {
		return json.MarshalIndent(maps[0], "", "  ")
	}
	return json.MarshalIndent(struct {
		Maps []*Map `json:"maps"`
	}{maps}, "", "  ")
}
