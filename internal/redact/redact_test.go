package redact

import (
	"strings"
	"testing"
)

// fill is a run of one letter standing in for a secret's body. The credential-shaped test values below are put
// together at run time from such runs, so that no literal in the source looks like a credential to a secret scanner.
func fill(c string, n int) string { return strings.Repeat(c, n) }

// pem is a PEM private-key armour line.
func pem(kind string) string { return "-----" + kind + " RSA " + "PRIVATE" + " KEY-----" }

// Every shape of credential is masked, and the text around it stays readable.
func TestSecrets(t *testing.T) {
	for _, c := range []struct{ in, keep, gone string }{
		{"Error: bad credentials: " + "gh" + "p_" + fill("a", 36), "Error: bad credentials:", fill("a", 8)},
		{"token " + "github" + "_pat_" + fill("b", 40) + " rejected", "rejected", fill("b", 8)},
		{"invalid x-api-key " + "sk" + "-ant-" + fill("c", 30), "invalid x-api-key", fill("c", 8)},
		{"Authorization: " + "Bear" + "er " + fill("d", 16), "Authorization", fill("d", 8)},
		{"GITHUB_TOK" + "EN=" + fill("e", 11) + " is set", "GITHUB_TOK" + "EN=[redacted] is set", fill("e", 8)},
		{`{"pass` + `word": "` + fill("f", 14) + `"}`, `"pass` + `word"`, fill("f", 8)},
		{"fatal: unable to access 'https://x-access-tok" + "en:" + fill("g", 10) + "@github.com/o/r.git/'",
			"github.com/o/r.git", fill("g", 8)},
		{"jwt " + "ey" + "J" + fill("h", 20) + "." + "ey" + "J" + fill("i", 20) + "." + fill("j", 10), "jwt", fill("i", 8)},
		{pem("BEGIN") + "\n" + fill("k", 64) + "\n" + pem("END") + " after", "after", fill("k", 8)},
	} {
		got := Secrets(c.in)
		if strings.Contains(got, c.gone) || !strings.Contains(got, c.keep) || !strings.Contains(got, "[redacted]") {
			t.Errorf("Secrets(%q) = %q: want %q kept, %q gone", c.in, got, c.keep, c.gone)
		}
	}
	for _, plain := range []string{"exit status 1", "fatal: repository 'o/r' not found", "rate limit: try again in 60s"} {
		if got := Secrets(plain); got != plain {
			t.Errorf("Secrets changed plain text %q to %q", plain, got)
		}
	}
}
