package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
	"github.com/badam1/personal-review-bot/internal/web"
)

// safeRecheck is how often safe mode reads the configuration again, for a fix made by hand rather than in Settings.
var safeRecheck = 10 * time.Second

// runSafe is the daemon while its configuration has problems: rather than exit (and be restarted in a loop by launchd,
// with the page that would fix it down), it serves Settings with the problems listed (see web.ServeSafe), and does
// nothing else: no polling, no reviews, no updates, no GitHub. Its database isn't opened either: the page's token is
// kept in memory. Once the configuration checks out, after a save or an edit by hand, it returns ErrRestart, and the
// daemon starts again as itself.
func runSafe(ctx context.Context, cfg config.Config, problems error) error {
	cfg.WebAddr = safeAddr(cfg.WebAddr)
	n := 1
	var ps config.Problems
	if errors.As(problems, &ps) {
		n = len(ps)
	}
	log.Printf("safe mode: %d problem(s) in the configuration, so the bot isn't polling or reviewing; they're listed on "+
		"%s/settings and by `personal-review-bot config check`, and it starts once they're fixed there or in %s",
		n, cfg.WebURL(), cfg.File())
	st, err := store.OpenMemory()
	if err != nil {
		return err
	}
	defer st.Close()
	fixed := make(chan struct{})
	var once sync.Once
	recheck := func() bool {
		if _, err := config.ValidateDir(cfg.ConfigDir); err != nil {
			return false
		}
		once.Do(func() { close(fixed) })
		return true
	}
	page, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- web.ServeSafe(page, pipeline.Deps{Cfg: cfg, Store: st, Log: log.Printf}, recheck) }()
	tick := time.NewTicker(safeRecheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-fixed:
			log.Printf("safe mode: the configuration checks out; starting again")
			stop()
			<-served // the page has let go of its address, for the daemon that takes over
			return ErrRestart
		case err := <-served:
			if err == nil {
				err = errors.New("stopped")
			}
			return fmt.Errorf("safe mode: the page on %s: %w", cfg.WebAddr, err)
		case <-tick.C:
			recheck()
		}
	}
}

// safeAddr is where safe mode serves the page: ADDR when it is an address on this computer, else the default one. A
// broken ADDR may be the very problem to fix.
func safeAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || n < 1 || n > 65535 {
		return config.Defaults["ADDR"]
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return config.Defaults["ADDR"]
	}
	return addr
}
