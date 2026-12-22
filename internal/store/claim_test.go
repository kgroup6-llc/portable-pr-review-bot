package store

import (
	"path/filepath"
	"testing"
)

func claimStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "reviews.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// Claim takes one queued review by its id, once: a second claim, or one of a review no longer queued, gets nothing.
func TestClaim(t *testing.T) {
	s := claimStore(t)
	id, _ := s.Insert(&Review{Repo: "o/r", Number: 1, Status: Queued})
	r, err := s.Claim(id)
	if err != nil || r == nil || r.Status != Running || r.StartedAt.IsZero() {
		t.Fatalf("Claim = %+v, %v; want it running, with its start", r, err)
	}
	if again, err := s.Claim(id); again != nil || err != nil {
		t.Errorf("a second Claim = %+v, %v; want nothing", again, err)
	}
	done, _ := s.Insert(&Review{Repo: "o/r", Number: 2, Status: Queued})
	_ = s.Finish(done, Ignored, "stopped", "", "")
	if r, err := s.Claim(done); r != nil || err != nil {
		t.Errorf("Claim of a stopped review = %+v, %v; want nothing", r, err)
	}
}

// FailRunning fails a review still running, and leaves one that already ended as it ended.
func TestFailRunning(t *testing.T) {
	s := claimStore(t)
	id, _ := s.Insert(&Review{Repo: "o/r", Number: 1, Status: Running})
	if ok, err := s.FailRunning(id, "panic: boom"); !ok || err != nil {
		t.Fatalf("FailRunning = %v, %v", ok, err)
	}
	if r, _ := s.Get(id); r.Status != Failed || r.Error != "panic: boom" || r.FinishedAt.IsZero() {
		t.Errorf("review = %q %q, want failed with the panic", r.Status, r.Error)
	}
	ended, _ := s.Insert(&Review{Repo: "o/r", Number: 2, Status: Running})
	_ = s.Finish(ended, AwaitingYou, "1 need you", "", "")
	if ok, _ := s.FailRunning(ended, "panic: late"); ok {
		t.Error("FailRunning changed a review that had already ended")
	}
	if r, _ := s.Get(ended); r.Status != AwaitingYou || r.Error != "" {
		t.Errorf("ended review = %q %q, want untouched", r.Status, r.Error)
	}
}
