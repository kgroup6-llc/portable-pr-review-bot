// Package panics keeps one bad review, poll or background check from taking the daemon down. It turns a panic into an
// error and logs where it happened, in short: the functions and the file and line of each, without argument values,
// build paths or anything that looks like a credential, so the log says what broke without what it was working on.
package panics

import (
	"fmt"
	"log"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/badam1/personal-review-bot/internal/redact"
)

// Error is a panic caught by Do or Caught.
type Error struct {
	Value string   // what it panicked with, credentials masked and cut short
	Stack []string // where, innermost first: "pipeline.run (pipeline.go:412)"
}

func (e *Error) Error() string { return "panic: " + e.Value }

// Log is where a caught panic is reported. Tests point it elsewhere.
var Log = log.Printf

// maxFrames is how much of the stack a caught panic logs: enough to find the line, short enough to read.
const maxFrames = 8

// Do runs f and returns its error, or the panic it raised as an *Error, logged under what (a PR, or the loop's name).
func Do(what string, f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = Caught(what, p)
		}
	}()
	return f()
}

// Caught turns a value recovered from a panic into an *Error and logs it under what. Call it from the deferred function
// that recovered, so the stack still shows where the panic happened.
func Caught(what string, p any) *Error {
	e := &Error{Value: Clean(fmt.Sprint(p)), Stack: frames(debug.Stack())}
	where := ""
	if len(e.Stack) > 0 {
		where = "\n\tat " + strings.Join(e.Stack, "\n\tat ")
	}
	Log("%s: recovered from a panic: %s%s", what, e.Value, where)
	return e
}

// maxValue is how much of a panic's value is kept.
const maxValue = 300

// Clean masks anything in s shaped like a credential (see redact.Secrets), puts it on one line and cuts it to maxValue
// runes.
func Clean(s string) string {
	s = strings.Join(strings.Fields(redact.Secrets(s)), " ")
	if r := []rune(s); len(r) > maxValue {
		s = string(r[:maxValue]) + "…"
	}
	return s
}

// frames reads a stack as debug.Stack prints it into "function (file:line)" lines, innermost first. The frames of the
// recovery itself (everything down to the runtime's panic) are dropped, and so are argument values and directories.
func frames(stack []byte) []string {
	lines := strings.Split(strings.TrimSpace(string(stack)), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "goroutine ") {
		lines = lines[1:]
	}
	type frame struct{ fn, at string }
	var all []frame
	for i := 0; i+1 < len(lines); i += 2 {
		fn, at := strings.TrimSpace(lines[i]), strings.TrimSpace(lines[i+1])
		fn = strings.TrimPrefix(fn, "created by ")
		if j := strings.Index(fn, " in goroutine "); j > 0 {
			fn = "go " + fn[:j]
		}
		if j := strings.LastIndex(fn, "("); j > 0 && strings.HasSuffix(fn, ")") {
			fn = fn[:j]
		}
		if j := strings.LastIndex(fn, "/"); j >= 0 {
			fn = fn[j+1:]
		}
		if j := strings.Index(at, " +0x"); j > 0 {
			at = at[:j]
		}
		all = append(all, frame{fn, filepath.Base(at)})
	}
	// Start below the runtime's panic: the frames above it are the deferred recovery, not where it broke.
	start := 0
	for i, f := range all {
		if f.fn == "panic" || strings.HasPrefix(f.fn, "runtime.gopanic") {
			start = i + 1
		}
	}
	var out []string
	for _, f := range all[start:] {
		if len(out) == maxFrames {
			break
		}
		out = append(out, f.fn+" ("+f.at+")")
	}
	return out
}
