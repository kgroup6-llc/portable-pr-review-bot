package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
	"github.com/badam1/personal-review-bot/internal/web"
)

// safeRecheck is how often safe mode reads the configuration again, for a fix made by hand rather than in Settings,
// and looks at its own binary, for a fixed version installed by hand or by `personal-review-bot update`.
var safeRecheck = 10 * time.Second

// Where safe mode's page goes when ADDR stays taken, and how it waits for an address to come free. Variables, so tests
// never touch the page's usual port.
var (
	safeFallback  = func() string { return config.Defaults["ADDR"] }
	bindRetryMax  = 30 * time.Second
	bindTriesEach = 3 // tries on one address before the other is tried
)

// executable is this binary's path (a seam for tests).
var executable = os.Executable

// runSafe is the daemon while its configuration has problems: rather than exit (and be restarted in a loop by launchd,
// with the page that would fix it down), it serves Settings with the problems listed (see web.ServeSafe), and does
// nothing else: no polling, no reviews, no updates, no GitHub. Its database isn't opened either: the page's token is
// kept in memory. It returns ErrRestart, for the daemon to start again, once the configuration checks out (after a
// save, or an edit by hand) or once its binary has been replaced (a fixed version installed).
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
		if _, err := config.ValidateDir(cfg.ConfigDir, config.Service); err != nil {
			return false
		}
		once.Do(func() { close(fixed) })
		return true
	}
	binary := binaryStamp()
	page, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveSafePage(page, cfg, func(c config.Config) error {
			return web.ServeSafe(page, pipeline.Deps{Cfg: c, Store: st, Log: log.Printf}, recheck)
		})
	}()
	tick := time.NewTicker(safeRecheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-fixed:
			log.Printf("safe mode: the configuration checks out; starting again")
			stop()
			<-served // the page has answered the save and let go of its address, for the daemon that takes over
			return ErrRestart
		case <-tick.C:
			if recheck() {
				continue // fixed: handled above
			}
			if now := binaryStamp(); now != binary && now != (stamp{}) {
				log.Printf("safe mode: the bot's binary was replaced; starting the new one")
				stop()
				<-served
				return ErrRestart
			}
		}
	}
}

// serveSafePage serves safe mode's page until ctx ends. When its address is taken it tries again, a second later and
// then less often, and after a few tries moves to the other address (ADDR and the default one, in turn), saying so once
// each time; the re-check goes on meanwhile, so a fix still takes effect.
func serveSafePage(ctx context.Context, cfg config.Config, serve func(config.Config) error) {
	addrs := []string{cfg.WebAddr}
	if fb := safeFallback(); fb != cfg.WebAddr {
		addrs = append(addrs, fb)
	}
	wait, tries, at := time.Second, 0, 0
	for ctx.Err() == nil {
		c := cfg
		c.WebAddr = addrs[at]
		err := serve(c)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("stopped")
		}
		if tries++; tries == 1 {
			log.Printf("safe mode: the page on %s: %v; trying again", c.WebAddr, err)
		}
		if errors.Is(err, syscall.EADDRINUSE) && tries >= bindTriesEach && len(addrs) > 1 {
			at, tries, wait = (at+1)%len(addrs), 0, time.Second
			log.Printf("safe mode: %s is taken; serving the page on %s instead", c.WebAddr, addrs[at])
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, bindRetryMax)
	}
}

// stamp tells one binary from another on disk: its file's identity, size and time.
type stamp struct {
	ino   uint64
	size  int64
	mtime time.Time
}

// binaryStamp is this binary's stamp now (zero when it can't be read).
func binaryStamp() stamp {
	exe, err := executable()
	if err != nil {
		return stamp{}
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return stamp{}
	}
	s := stamp{size: fi.Size(), mtime: fi.ModTime()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		s.ino = uint64(sys.Ino)
	}
	return s
}

// safeAddr is where safe mode serves the page: ADDR when it is an address on this computer (see config.LoopbackAddr),
// else the default one. A broken ADDR may be the very problem to fix.
func safeAddr(addr string) string {
	if config.LoopbackAddr(addr) != nil {
		return config.Defaults["ADDR"]
	}
	return addr
}
