package review

import (
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/BurntSushi/toml"
)

const (
	MaxRulesSize            = 64 << 10
	MaxPatterns             = 200
	MaxFlows                = 30
	DefaultLargeChangeLines = 400
	maxLargeChangeLines     = 1_000_000
)

var ErrRulesUnreadable = errors.New("could not be read from the stored files")

var flowName = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

type Rules struct {
	Critical         []Matcher
	Flows            []Flow
	LargeChangeLines int
}

type Flow struct {
	Name     string
	Paths    []Matcher
	Critical bool
}

type rulesFile struct {
	Version  *int `toml:"version"`
	Critical struct {
		Paths []string `toml:"paths"`
	} `toml:"critical"`
	Flows map[string]struct {
		Paths    []string `toml:"paths"`
		Critical bool     `toml:"critical"`
	} `toml:"flows"`
	Thresholds struct {
		LargeChangeLines *int `toml:"large_change_lines"`
	} `toml:"thresholds"`
}

func Default() Rules {
	return Rules{LargeChangeLines: DefaultLargeChangeLines}
}

func Parse(data []byte) (Rules, error) {
	if len(data) > MaxRulesSize {
		return Rules{}, fmt.Errorf("the file is larger than %d KiB", MaxRulesSize>>10)
	}

	var f rulesFile
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return Rules{}, fmt.Errorf("parse review rules: %w", err)
	}

	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return Rules{}, fmt.Errorf("unknown key %q", undecoded[0].String())
	}

	if f.Version != nil && *f.Version != 1 {
		return Rules{}, fmt.Errorf("version %d is not supported, only 1", *f.Version)
	}

	if len(f.Flows) > MaxFlows {
		return Rules{}, fmt.Errorf("%d flows, at most %d", len(f.Flows), MaxFlows)
	}

	total := len(f.Critical.Paths)
	for _, fl := range f.Flows {
		total += len(fl.Paths)
	}

	if total > MaxPatterns {
		return Rules{}, fmt.Errorf("%d patterns, at most %d", total, MaxPatterns)
	}

	rules := Default()
	if lines := f.Thresholds.LargeChangeLines; lines != nil {
		if *lines < 1 || *lines > maxLargeChangeLines {
			return Rules{}, fmt.Errorf("large_change_lines must be 1–%d", maxLargeChangeLines)
		}

		rules.LargeChangeLines = *lines
	}

	if rules.Critical, err = compileAll(f.Critical.Paths); err != nil {
		return Rules{}, fmt.Errorf("critical: %w", err)
	}

	for name, fl := range f.Flows {
		if !flowName.MatchString(name) {
			return Rules{}, fmt.Errorf("flow name %q: use 1–64 of a-z, 0-9, _ and -", name)
		}

		paths, err := compileAll(fl.Paths)
		if err != nil {
			return Rules{}, fmt.Errorf("flow %s: %w", name, err)
		}

		rules.Flows = append(rules.Flows, Flow{Name: name, Paths: paths, Critical: fl.Critical})
	}

	sort.Slice(rules.Flows, func(i, j int) bool { return rules.Flows[i].Name < rules.Flows[j].Name })

	return rules, nil
}

func compileAll(patterns []string) ([]Matcher, error) {
	var out []Matcher
	for _, p := range patterns {
		m, err := Compile(p)
		if err != nil {
			return nil, err
		}

		out = append(out, m)
	}

	return out, nil
}
