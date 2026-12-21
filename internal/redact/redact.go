// Package redact masks credentials in text bound for a log or an error: a subprocess's stderr, a panic's value. What a
// tool echoes back (a rejected token, a URL with its password) must not land in the daemon's log.
package redact

import "regexp"

// secrets are the shapes a credential takes in such text, each with what replaces it: a private key, GitHub and API
// tokens, a JWT, a bearer or basic header, a URL's user:password, a key=value pair that names one (the name is kept).
var secrets = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), "[redacted]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), "[redacted]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`), "[redacted]"},
	{regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 [redacted]"},
	{regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`), "://[redacted]@"},
	{regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|authorization)("?\s*[=:]\s*"?)[^\s"',;]+`), "$1$2[redacted]"},
}

// Secrets returns s with anything shaped like a credential replaced by "[redacted]". Mask before cutting text short:
// a token cut in half no longer looks like one.
func Secrets(s string) string {
	for _, x := range secrets {
		s = x.re.ReplaceAllString(s, x.with)
	}
	return s
}
