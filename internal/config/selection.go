package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// SelectChannels returns the channels an instance should run, given a selection spec (the --channels flag, or the
// CHANNELS environment variable). An empty spec selects all of them.
//
// Otherwise the spec is a comma- or space-separated list of name patterns — regular expressions, full-matched against
// channel names — and a pattern prefixed with "!" excludes. A channel is selected when it matches at least one include
// (or there are no includes) and no exclude. A pattern, include or exclude, that matches no channel is an error, as is a
// spec that selects nothing, so a typo fails fast at startup rather than silently running the wrong set: an exclude
// like "!prodd" that matches nothing would otherwise leave the channel it meant running.
func SelectChannels(chs []Channel, spec string) ([]Channel, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return chs, nil
	}
	includes, excludes, err := channelPatterns(spec)
	if err != nil {
		return nil, err
	}
	matches := func(re *regexp.Regexp) bool {
		return slices.ContainsFunc(chs, func(ch Channel) bool { return re.MatchString(ch.Name) })
	}
	for _, p := range includes {
		if !matches(p.re) {
			return nil, fmt.Errorf("--channels: %q matches no channel", p.src)
		}
	}
	for _, p := range excludes {
		if !matches(p.re) {
			return nil, fmt.Errorf("--channels: !%s excludes no channel; is the name right?", p.src)
		}
	}
	var out []Channel
	for _, ch := range chs {
		if len(includes) > 0 && !slices.ContainsFunc(includes, func(p pattern) bool { return p.re.MatchString(ch.Name) }) {
			continue
		}
		if slices.ContainsFunc(excludes, func(p pattern) bool { return p.re.MatchString(ch.Name) }) {
			continue
		}
		out = append(out, ch)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--channels %q selects no channel", spec)
	}
	return out, nil
}

// pattern is one name pattern of a channel selection, as written and compiled.
type pattern struct {
	src string
	re  *regexp.Regexp
}

// channelPatterns reads a selection spec into the patterns it includes and those it excludes (written with a !).
func channelPatterns(spec string) (includes, excludes []pattern, err error) {
	for _, tok := range strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		src, exclude := strings.CutPrefix(tok, "!")
		re, err := regexp.Compile("^(?:" + src + ")$")
		if err != nil {
			return nil, nil, fmt.Errorf("--channels pattern %q: %w", tok, err)
		}
		if exclude {
			excludes = append(excludes, pattern{src, re})
		} else {
			includes = append(includes, pattern{src, re})
		}
	}
	return includes, excludes, nil
}
