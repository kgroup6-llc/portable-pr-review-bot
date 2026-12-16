package store

import (
	"slices"
	"testing"
)

func TestFiles(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.Insert(&Review{Repo: "acme/web", Number: 1, URL: "u", Status: Queued})
	if err != nil {
		t.Fatal(err)
	}
	if fs, known, err := st.Files(id); err != nil || known || len(fs) != 0 {
		t.Fatalf("before: %v %v %v", fs, known, err)
	}
	if err := st.SetFiles(id, []string{"b.go", "a.go", "a.go"}); err != nil {
		t.Fatal(err)
	}
	if fs, known, _ := st.Files(id); !known || !slices.Equal(fs, []string{"a.go", "b.go"}) {
		t.Errorf("after: %v %v", fs, known)
	}
	if err := st.SetFiles(id, []string{"c.go"}); err != nil {
		t.Fatal(err)
	}
	if fs, _, _ := st.Files(id); !slices.Equal(fs, []string{"c.go"}) {
		t.Errorf("a second set replaces the first: %v", fs)
	}
}
