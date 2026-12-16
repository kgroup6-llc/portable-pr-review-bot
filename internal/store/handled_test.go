package store

import (
	"testing"
	"time"
)

// Handled lists what ended since a time with nothing left to do, newest first: decided, approved by the bot, skipped,
// stopped or closed out. Reviews a re-review replaced, and failed, held, waiting or running ones, stay out.
func TestHandled(t *testing.T) {
	s := openTest(t)
	add := func(number int, status, decision string) int64 {
		id, err := s.Insert(&Review{Repo: "acme/infra", Number: number, Title: "PR", Status: Running})
		if err != nil {
			t.Fatal(err)
		}
		if status != Running {
			if err := s.Finish(id, status, decision, "", ""); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	mine := add(1, Done, "you posted 2 and approved")
	bot := add(2, Done, "approved by the bot: score 80/100, nothing to post")
	add(3, Done, "superseded by review 9")
	add(4, Failed, "failed")
	add(5, AwaitingYou, "1 need you")
	add(6, Held, HeldOff)
	add(7, Running, "")
	quiet := add(8, Ignored, "skipped: idle")

	got, err := s.Handled(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if len(ids) != 3 || ids[0] != quiet || ids[1] != bot || ids[2] != mine {
		t.Errorf("handled = %v, want [%d %d %d] (newest first)", ids, quiet, bot, mine)
	}
	if later, _ := s.Handled(time.Now().Add(time.Hour)); len(later) != 0 {
		t.Errorf("nothing ended after now, got %d", len(later))
	}
}

// Since returns what was created since a time, dry runs left out.
func TestSince(t *testing.T) {
	s := openTest(t)
	a, _ := s.Insert(&Review{Repo: "acme/infra", Number: 1, Status: Queued})
	_, _ = s.Insert(&Review{Repo: "acme/infra", Number: 2, Status: Queued, DryRun: true})
	got, err := s.Since(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != a {
		t.Errorf("since = %+v, want only review %d", got, a)
	}
}
