package agents

import (
	"strings"
	"testing"
)

// The review prompt says where the PR lands only when the owner's map has something to say.
func TestPromptLanding(t *testing.T) {
	render := func(landing string) string {
		var b strings.Builder
		in := Input{Repo: "acme/payments", Number: 1, Base: "main", Owner: "octocat", Landing: landing}
		if err := Builtin().prompts["review"].Execute(&b, promptData{Input: in, Area: "logic", Focus: "edge cases"}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	land := "- Production › Capture service [critical]: internal/gateway/capture.go"
	got := render(land)
	for _, w := range []string{"Where this PR lands, from @octocat's own map", land, "[critical] or [high]"} {
		if !strings.Contains(got, w) {
			t.Errorf("review prompt is missing %q", w)
		}
	}
	if none := render(""); strings.Contains(none, "Where this PR lands") {
		t.Error("the prompt talks about a map when there is none")
	}
}
