package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/gitpath"
)

// mapCmd manages the map database: your own description of your infrastructure, kept apart from the reviews and
// outside every repository.
func mapCmd(cfg config.Config, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("map: import <file> [--replace], export [-o <file>] [<repo>], stats, clear [<repo>] or example")
	}
	sub, args := args[0], args[1:]
	replace := slices.Contains(args, "--replace") || slices.Contains(args, "-replace")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--replace" || a == "-replace" })
	path := cfg.MapDBPath()
	switch sub {
	case "import":
		if len(args) != 1 {
			return errors.New("map import <file> [--replace]")
		}
		maps, err := readMaps(args[0])
		if err != nil {
			return err
		}
		db, err := archmap.Open(path)
		if err != nil {
			return err
		}
		defer db.Close()
		for _, m := range maps {
			if err := db.Import(m, filepath.Base(args[0]), replace); err != nil {
				if errors.Is(err, archmap.ErrExists) {
					return fmt.Errorf("%s has a map already: add --replace to swap it for this file's", m.Repo)
				}
				return err
			}
			fmt.Fprintf(out, "%s: %d zones, %d nodes, %d edges, %d rules\n", m.Repo, len(m.Zones), len(m.Nodes), len(m.Edges), len(m.Rules))
		}
		fmt.Fprintf(out, "Saved in %s\n", path)
		if !cfg.Map {
			fmt.Fprintln(out, "The Map is off: turn it on in Settings › Map, or set MAP=1.")
		}
		return nil
	case "export":
		file := ""
		if len(args) >= 2 && args[0] == "-o" {
			file, args = args[1], args[2:]
		}
		book, err := archmap.Cached(path)
		if err != nil {
			return err
		}
		maps := book.Maps
		if len(args) == 1 {
			m := book.For(args[0])
			if m == nil {
				return fmt.Errorf("no map of %s", args[0])
			}
			maps = []*archmap.Map{m}
		}
		if len(maps) == 0 {
			return errors.New("the map database holds no map")
		}
		data, err := archmap.Export(maps)
		if err != nil {
			return err
		}
		if file == "" {
			_, err = out.Write(append(data, '\n'))
			return err
		}
		if gitpath.InsideWorkTree(file) {
			return errors.New("refusing to write the map inside a git repository: it describes your infrastructure, so keep it out of every repo")
		}
		return os.WriteFile(file, append(data, '\n'), 0o600)
	case "stats":
		db, err := archmap.Open(path)
		if err != nil {
			return err
		}
		defer db.Close()
		stats, err := db.Stats()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Map database: %s\n", path)
		if len(stats) == 0 {
			fmt.Fprintln(out, "No maps yet: personal-review-bot map import <file>")
			return nil
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "REPO\tZONES\tNODES\tEDGES\tRULES\tFROM\tIMPORTED")
		for _, s := range stats {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%s\t%s\n", s.Repo, s.Zones, s.Nodes, s.Edges, s.Rules, s.Source, s.ImportedAt.Local().Format("2006-01-02 15:04"))
		}
		return tw.Flush()
	case "clear":
		db, err := archmap.Open(path)
		if err != nil {
			return err
		}
		defer db.Close()
		repo := ""
		if len(args) == 1 {
			repo = args[0]
		}
		n, err := db.Clear(repo)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed %d map(s)\n", n)
		return nil
	case "example":
		_, err := out.Write(archmap.ExampleFile())
		return err
	}
	return fmt.Errorf("map %s: not a map command (import, export, stats, clear, example)", sub)
}

// readMaps reads and checks a map file, refusing one too big to be a map.
func readMaps(file string) ([]*archmap.Map, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, archmap.MaxFile+1))
	if err != nil {
		return nil, err
	}
	maps, err := archmap.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return maps, nil
}
