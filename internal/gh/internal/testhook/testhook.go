// Package testhook lets internal/gh/ghtest reach what package gh keeps unexported, so test scaffolding stays out of
// gh's API. Only packages under internal/gh can import it.
package testhook

import "time"

// PausedClient is set by package gh: a *gh.Client whose calls GitHub has refused until until.
var PausedClient func(login string, until time.Time) any
