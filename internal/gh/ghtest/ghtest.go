// Package ghtest builds GitHub clients for the tests of code that uses them. Nothing outside tests imports it.
package ghtest

import (
	"time"

	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/gh/internal/testhook"
)

// PausedClient is a client whose calls GitHub has refused until until, as if it had answered that none are left. It
// never reaches GitHub, and its rate-limit state is its own.
func PausedClient(login string, until time.Time) *gh.Client {
	return testhook.PausedClient(login, until).(*gh.Client)
}
