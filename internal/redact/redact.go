// Package redact masks credentials in text bound for a log or an error: a subprocess's stderr, a panic's value. What a
// tool echoes back (a rejected token, a URL with its password) must not land in the daemon's log, and what it says
// about credentials in words ("use a personal access token instead") must stay readable.
package redact

import (
	"regexp"
	"strings"
)

// secrets are the shapes a credential takes in such text, each with what replaces it: a private key, GitHub and API
// tokens, a JWT, a URL's user:password, and a value given for a password or an API key (the name is kept).
var secrets = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), "[redacted]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`), "[redacted]"},
	{regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`), "://[redacted]@"},
	{regexp.MustCompile(`(?i)(password|passwd|api[_-]?key)(["']?\s*[=:]\s*["']?)[^\s"',;]+`), "$1$2[redacted]"},
}

// spoken are the words that introduce a credential in a header, a variable or a message ("Bearer …", "GITHUB_TOKEN=…",
// "client_secret: …"), but also appear in plain sentences ("Basic authentication failed", "error validating token: HTTP
// 401", "error: secret: not found"). What follows one is masked only when it looks like a credential (see credential).
var spoken = regexp.MustCompile(`(?i)(bearer|basic|token|authorization|secret)(["']?\s*[=:]?\s*["']?)([A-Za-z0-9._~+/=-]+)`)

// credential reports whether a word looks like a credential rather than a word of a sentence: 20 or more characters,
// or 12 or more with a digit among them.
func credential(w string) bool {
	return len(w) >= 20 || len(w) >= 12 && strings.ContainsAny(w, "0123456789")
}

// Secrets returns s with anything shaped like a credential replaced by "[redacted]". Mask before cutting text short:
// a token cut in half no longer looks like one.
func Secrets(s string) string {
	for _, x := range secrets {
		s = x.re.ReplaceAllString(s, x.with)
	}
	// One word after another: when what follows a word isn't a credential, the scan goes on right after the word, so in
	// "Authorization: Bearer …" the Bearer's value is looked at too.
	var b strings.Builder
	for {
		m := spoken.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		if credential(s[m[6]:m[7]]) {
			b.WriteString(s[:m[6]] + "[redacted]")
			s = s[m[7]:]
			continue
		}
		b.WriteString(s[:m[3]])
		s = s[m[3]:]
	}
}
