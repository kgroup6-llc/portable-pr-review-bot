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
	mixed := fill("a1", 10) // 20 characters with digits: a credential's shape
	for _, c := range []struct{ in, keep, gone string }{
		{"Error: bad credentials: " + "gh" + "p_" + fill("a", 36), "Error: bad credentials:", fill("a", 8)},
		{"token " + "github" + "_pat_" + fill("b", 40) + " rejected", "rejected", fill("b", 8)},
		{"invalid x-api-key " + "sk" + "-ant-" + fill("c", 30), "invalid x-api-key", fill("c", 8)},
		{"Authorization: " + "Bear" + "er " + fill("d", 24), "Authorization", fill("d", 8)},
		{"GITHUB_TOK" + "EN=" + mixed + " is set", "GITHUB_TOK" + "EN=[redacted] is set", mixed},
		{`{"pass` + `word": "` + fill("f", 14) + `"}`, `"pass` + `word"`, fill("f", 8)},
		{`{'pass` + `word': 'x'}`, `'pass` + `word': '[redacted]'`, "'x'"},
		{"api" + "_key: '" + fill("g1", 6) + "'", "api" + "_key: '[redacted]'", fill("g1", 4)},
		{"fatal: unable to access 'https://x-access-tok" + "en:" + fill("h", 10) + "@github.com/o/r.git/'",
			"github.com/o/r.git", fill("h", 8)},
		{"jwt " + "ey" + "J" + fill("i", 20) + "." + "ey" + "J" + fill("j", 20) + "." + fill("k", 10), "jwt", fill("j", 8)},
		{pem("BEGIN") + "\n" + fill("l", 64) + "\n" + pem("END") + " after", "after", fill("l", 8)},
		{"HTTP 401: Bad credentials; header Authori" + "zation: tok" + "en " + mixed, "Bad credentials", mixed},
		{"GITHUB_WEBHOOK_SEC" + "RET=" + mixed, "GITHUB_WEBHOOK_SEC" + "RET=[redacted]", mixed},
		{"client_sec" + "ret: '" + fill("m", 24) + "'", "client_sec" + "ret: '[redacted]'", fill("m", 8)},
	} {
		got := Secrets(c.in)
		if strings.Contains(got, c.gone) || !strings.Contains(got, c.keep) || !strings.Contains(got, "[redacted]") {
			t.Errorf("Secrets(%q) = %q: want %q kept, %q gone", c.in, got, c.keep, c.gone)
		}
	}
}

// What git, gh and claude say about credentials in words stays as it is: only a credential itself is masked.
func TestSecretsLeavesMessagesAlone(t *testing.T) {
	for _, plain := range []string{
		"exit status 1",
		"fatal: repository 'o/r' not found",
		"rate limit: try again in 60s",
		"remote: Support for password authentication was removed on August 13, 2021.",
		"remote: Please use a personal access token instead.",
		"fatal: Authentication failed for 'https://github.com/o/r.git/'",
		"fatal: could not read Username for 'https://github.com': terminal prompts disabled",
		"error validating token: HTTP 401: Bad credentials (https://api.github.com/user)",
		"To get started with GitHub CLI, please run:  gh auth login",
		"token required for this operation",
		"Basic authentication failed",
		"Invalid API key · Please run /login",
		"OAuth token has expired. Please obtain a new token or refresh your existing token.",
		"secret scanning found nothing",
		"error: secret: not found",
		"the secret is missing from the vault",
	} {
		if got := Secrets(plain); got != plain {
			t.Errorf("Secrets changed plain text %q to %q", plain, got)
		}
	}
}
