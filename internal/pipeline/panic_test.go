package pipeline

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/badam1/personal-review-bot/internal/panics"
	"github.com/badam1/personal-review-bot/internal/store"
)

// quietPanics collects what caught panics log, rather than printing it.
func quietPanics(t *testing.T) *[]string {
	t.Helper()
	var logged []string
	old := panics.Log
	panics.Log = func(format string, args ...any) { logged = append(logged, format) }
	t.Cleanup(func() { panics.Log = old })
	return &logged
}

func panicStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reviews.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// A review that panics is marked failed with the panic, and Run returns: the worker and the daemon go on.
func TestRunPanicFailsTheReview(t *testing.T) {
	logged := quietPanics(t)
	st := panicStore(t)
	id, _ := st.Insert(&store.Review{Repo: "o/r", Number: 7, Status: store.Running})
	calls := 0
	d := Deps{Store: st, Log: func(string, ...any) {
		if calls++; calls == 1 {
			panic("the first log line panics")
		}
	}}
	if err := Run(context.Background(), d, id); err != nil {
		t.Fatalf("Run = %v", err)
	}
	r, _ := st.Get(id)
	if r.Status != store.Failed || r.Error != "panic: the first log line panics" {
		t.Errorf("review %s %q, want failed with the panic", r.Status, r.Error)
	}
	if len(*logged) != 1 {
		t.Errorf("logged %d panics, want 1", len(*logged))
	}
}

// A panic while recording a failure (past the review's own guard) is caught by Run's: the review still ends failed,
// not running until a restart.
func TestRunPanicPastItsGuard(t *testing.T) {
	logged := quietPanics(t)
	st := panicStore(t)
	id, _ := st.Insert(&store.Review{Repo: "o/r", Number: 8, Status: store.Running})
	d := Deps{Store: st, Log: func(string, ...any) { panic("every log line panics") }}
	if err := Run(context.Background(), d, id); err != nil {
		t.Fatalf("Run = %v", err)
	}
	r, _ := st.Get(id)
	if r.Status != store.Failed || !strings.HasPrefix(r.Error, "panic: every log line panics") {
		t.Errorf("review %s %q, want failed with the panic", r.Status, r.Error)
	}
	if len(*logged) != 2 {
		t.Errorf("logged %d panics, want 2 (the review's own guard, then Run's)", len(*logged))
	}
}

// reviewLabel names the PR, or the review's id when the PR can't be read.
func TestReviewLabel(t *testing.T) {
	quietPanics(t)
	st := panicStore(t)
	id, _ := st.Insert(&store.Review{Repo: "o/r", Number: 9, Status: store.Running})
	if got := reviewLabel(Deps{Store: st}, id); got != "o/r#9" {
		t.Errorf("label %q", got)
	}
	if got := reviewLabel(Deps{}, 42); got != "review 42" {
		t.Errorf("label without a store %q", got)
	}
}
