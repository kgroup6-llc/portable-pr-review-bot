package archmap

import _ "embed"

// example.json is two made-up maps of a made-up org, acme: what the demo shows, what the tests use, and what Settings
// offers to try the Map with before you load your own. Nothing in it describes a real system.
//
//go:embed example.json
var example []byte

// Example is the example maps, ready to use.
func Example() []*Map {
	maps, err := Parse(example)
	if err != nil {
		panic("archmap: the example map is broken: " + err.Error())
	}
	return maps
}

// ExampleFile is the example as a file, to show the format.
func ExampleFile() []byte { return example }
