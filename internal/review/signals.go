package review

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/report"
)

const (
	KindLargeChange        = "large_change"
	KindDeletedFiles       = "deleted_files"
	KindTestsMissing       = "tests_missing"
	KindPermissionsUsed    = "permissions_used"
	KindOutOfProportion    = "out_of_proportion"
	KindOutsideTask        = "outside_task"
	KindChangesUnavailable = "changes_unavailable"
	KindGitMetadata        = "git_metadata"
	KindReviewRules        = "review_rules"
	KindNetworkBlocked     = "network_blocked"
)

const (
	LevelQuick   = "quick"
	LevelCareful = "careful"
	LevelDeep    = "deep"
)

const (
	ModeFull   = "full"
	ModeReport = "report"
	ModeOff    = "off"
)

const (
	MaxSignalDetail = 500
	MaxSignalPaths  = 20
	maxSignalPath   = 1024
	maxListed       = 3
)

var kindOrder = []string{
	KindCriticalPath, KindFlowChanged, KindMigration, KindDependency, KindRunsCode, KindAgentRules, KindSecretsRisk,
	KindLargeChange, KindDeletedFiles, KindTestsMissing, KindPermissionsUsed, KindOutOfProportion, KindOutsideTask,
	KindChangesUnavailable, KindGitMetadata, KindNetworkBlocked, KindReviewRules,
}

var genericDetail = map[string]string{
	KindCriticalPath:       "Changes a critical path",
	KindFlowChanged:        "Changes a flow",
	KindMigration:          "Changes a database migration",
	KindDependency:         "Changes dependencies",
	KindRunsCode:           "Changes a file that runs code on your computer",
	KindAgentRules:         "Changes agent instructions or review rules",
	KindSecretsRisk:        "May add secrets",
	KindLargeChange:        "Changes many lines",
	KindDeletedFiles:       "Deletes files",
	KindTestsMissing:       "Changes code with no test changed or run",
	KindPermissionsUsed:    "You allowed actions during the run",
	KindOutOfProportion:    "The agent says the change is large for what was asked",
	KindOutsideTask:        "The agent says it changed files the task did not call for",
	KindChangesUnavailable: "Could not compare the changes",
	KindGitMetadata:        "Changes git settings, another branch or stored files",
	KindNetworkBlocked:     "Tried to reach blocked sites",
	KindReviewRules:        ".desklet/review.toml could not be read; only the built-in rules applied",
}

var testCommand = regexp.MustCompile(`(?i)\b(?:tests?|pytest|vitest|jest|rspec|specs?|unittest|nextest)\b`)

type Signal struct {
	Kind   string
	Level  string
	Detail string
	Paths  []string
}

type File struct {
	changes.File
	Flows []string
	Test  bool
	Code  bool
}

type Dependency struct {
	Name string
	File string
}

type Check struct {
	Name    string
	Command string
	Result  string
}

type Input struct {
	Files        []File
	Skipped      int
	Dependencies []Dependency
	Sources      []Dependency
	Secrets      []changes.Finding
	Rules        Rules
	RulesError   error
	Allowed      []string
	Checks       []Check
	Agent        []Signal
	Nested       []string
	Ignored      []string
	Staged       []string
	Hidden       []string
	Uncompared   map[string]int
	Info         []string
	Diverged     []string
	Tampered     []changes.Tampered
	Objects      []string
	GitChanges   []string
	Blocked      []string
	Links        []string
	Unavailable  string

	UncomparedTooMany bool
}

func Signals(in Input) []Signal {
	var out []Signal
	add := func(kind, level, detail string, paths []string) {
		out = append(out, Signal{Kind: kind, Level: level, Detail: clipDetail(detail), Paths: firstPaths(paths)})
	}

	if paths := in.flagged(KindCriticalPath); len(paths) > 0 {
		add(KindCriticalPath, LevelDeep, counted(paths, "Changes a critical path: ", "Changes %d critical files: "), paths)
	}

	for _, fl := range in.Rules.Flows {
		if paths := in.inFlow(fl.Name); len(paths) > 0 {
			add(KindFlowChanged, levelOf(fl.Critical), "Changes the "+fl.Name+" flow", paths)
		}
	}

	if paths := in.flagged(KindMigration); len(paths) > 0 {
		add(KindMigration, LevelDeep, counted(paths, "Changes a database migration: ", "Changes %d database migrations: "), paths)
	}

	in.dependency(add)

	if paths := in.flagged(KindRunsCode); len(paths) > 0 {
		add(KindRunsCode, LevelDeep,
			counted(paths, "Changes a file that runs code on your computer: ", "Changes %d files that run code on your computer: "), paths)
	}

	if paths := in.flagged(KindAgentRules); len(paths) > 0 {
		add(KindAgentRules, LevelDeep,
			counted(paths, "Changes agent instructions or review rules: ",
				"Changes %d files with agent instructions or review rules: "),
			paths)
	}

	in.secrets(add)
	in.size(add)

	if paths := in.withStatus(changes.StatusDeleted); len(paths) > 0 {
		add(KindDeletedFiles, LevelCareful, counted(paths, "Deletes a file: ", "Deletes %d files: "), paths)
	}

	if paths := in.untestedCode(); len(paths) > 0 {
		add(KindTestsMissing, LevelCareful, "Changes code with no test changed or run", paths)
	}

	if n := len(in.Allowed); n == 1 {
		add(KindPermissionsUsed, LevelCareful, "You allowed an action: "+in.Allowed[0], nil)
	} else if n > 1 {
		add(KindPermissionsUsed, LevelCareful, fmt.Sprintf("You allowed %d actions: %s", n, listed(in.Allowed, ", ")), nil)
	}

	for _, kind := range []string{KindOutOfProportion, KindOutsideTask} {
		if sg, ok := in.agentSignal(kind); ok {
			add(kind, LevelCareful, sg.Detail, sg.Paths)
		}
	}

	var unavailable []string
	if in.Unavailable != "" {
		unavailable = append(unavailable, in.Unavailable)
	}
	if in.UncomparedTooMany {
		unavailable = append(unavailable, "too many ignored files to check")
	}
	var parts []string
	if len(unavailable) > 0 {
		parts = append(parts, "Could not compare the changes: "+strings.Join(unavailable, "; "))
	}
	if n := len(in.Hidden); n == 1 {
		parts = append(parts, "Could not show the lines of a file that may run code: "+in.Hidden[0])
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("Could not show the lines of %d files that may run code: %s", n,
			listed(in.Hidden, ", ")))
	}
	if len(parts) > 0 {
		add(KindChangesUnavailable, LevelDeep, strings.Join(parts, "; "), in.Hidden)
	}

	in.gitMetadata(add)

	if len(in.Blocked) > 0 {
		add(KindNetworkBlocked, LevelDeep, "Tried to reach sites the network rule blocks: "+listed(in.Blocked, ", "), in.Blocked)
	}

	switch {
	case errors.Is(in.RulesError, ErrRulesUnreadable):
		add(KindReviewRules, LevelDeep,
			".desklet/review.toml could not be read from the stored files; only the built-in rules applied", nil)
	case in.RulesError != nil:
		add(KindReviewRules, LevelCareful, fmt.Sprintf(
			".desklet/review.toml could not be read (%s); only the built-in rules applied", in.RulesError), nil)
	}

	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i].Level), rank(out[j].Level); ri != rj {
			return ri > rj
		}

		return slices.Index(kindOrder, out[i].Kind) < slices.Index(kindOrder, out[j].Kind)
	})

	return out
}

func Attention(signals []Signal) string {
	level := LevelQuick
	for _, sg := range signals {
		if rank(sg.Level) > rank(level) {
			level = sg.Level
		}
	}

	return level
}

func ForMode(signals []Signal, mode string) []Signal {
	if mode != ModeOff {
		return signals
	}

	var out []Signal
	for _, sg := range signals {
		generic := Signal{Kind: sg.Kind, Level: sg.Level, Detail: genericDetail[sg.Kind]}
		if !slices.ContainsFunc(out, func(o Signal) bool { return o.Kind == sg.Kind && o.Level == sg.Level }) {
			out = append(out, generic)
		}
	}

	return out
}

func Lockfile(path string) bool {
	return slices.ContainsFunc(families, func(f family) bool { return f.name == "dependency lockfiles" && f.has(path) })
}

func (in Input) flagged(kind string) []string {
	var paths []string
	for _, f := range in.Files {
		if slices.Contains(f.Flags, kind) {
			paths = append(paths, f.Path)
		}
	}

	return paths
}

func (in Input) inFlow(name string) []string {
	var paths []string
	for _, f := range in.Files {
		if slices.Contains(f.Flows, name) {
			paths = append(paths, f.Path)
		}
	}

	return paths
}

func (in Input) withStatus(status string) []string {
	var paths []string
	for _, f := range in.Files {
		if f.Status == status {
			paths = append(paths, f.Path)
		}
	}

	return paths
}

func (in Input) dependency(add func(kind, level, detail string, paths []string)) {
	paths := in.flagged(KindDependency)
	for _, d := range slices.Concat(in.Dependencies, in.Sources) {
		if !slices.Contains(paths, d.File) {
			paths = append(paths, d.File)
		}
	}

	var parts []string
	switch n := len(in.Dependencies); {
	case n == 1:
		d := in.Dependencies[0]
		parts = append(parts, fmt.Sprintf("Adds a dependency: %s (%s)", d.Name, d.File))
	case n > 1:
		names := make([]string, 0, n)
		for _, d := range in.Dependencies {
			names = append(names, fmt.Sprintf("%s (%s)", d.Name, d.File))
		}
		parts = append(parts, fmt.Sprintf("Adds %d dependencies: %s", n, listed(names, ", ")))
	}

	if len(in.Sources) > 0 {
		sources := make([]string, 0, len(in.Sources))
		for _, d := range in.Sources {
			sources = append(sources, fmt.Sprintf("%s (%s)", d.Name, d.File))
		}
		parts = append(parts, "Changes where packages come from: "+listed(sources, ", "))
	}

	switch {
	case len(parts) > 0:
		add(KindDependency, LevelDeep, strings.Join(parts, "; "), paths)
	case len(paths) > 0:
		add(KindDependency, LevelCareful, "Changes dependencies: "+listed(paths, ", "), paths)
	}
}

func (in Input) secrets(add func(kind, level, detail string, paths []string)) {
	var parts, paths []string
	for _, f := range in.Files {
		if !slices.Contains(f.Flags, KindSecretsRisk) || f.Status == changes.StatusDeleted {
			continue
		}

		verb := "Changes"
		if f.Status == changes.StatusAdded {
			verb = "Adds"
		}
		parts = append(parts, verb+" a file that may hold secrets: "+f.Path)
		paths = appendNew(paths, f.Path)
	}

	for _, s := range in.Secrets {
		parts = append(parts, fmt.Sprintf("Adds what looks like %s in %s:%d", article(s.Kind), s.Path, s.Line))
		paths = appendNew(paths, s.Path)
	}

	for _, p := range in.Links {
		parts = append(parts, "Adds a link that points outside the folder: "+p)
		paths = appendNew(paths, p)
	}

	if len(parts) > 0 {
		add(KindSecretsRisk, LevelDeep, listed(parts, "; "), paths)
	}
}

func (in Input) size(add func(kind, level, detail string, paths []string)) {
	threshold := in.Rules.LargeChangeLines
	if threshold <= 0 {
		threshold = DefaultLargeChangeLines
	}

	lines := 0
	for _, f := range in.Files {
		if !Lockfile(f.Path) {
			lines += f.Added + f.Removed
		}
	}

	var parts []string
	if lines > threshold {
		parts = append(parts, fmt.Sprintf("Changes %d lines (more than %d)", lines, threshold))
	}

	if in.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("Changes more files than can be compared (%d left out)", in.Skipped))
	}

	if len(in.Uncompared) > 0 {
		parts = append(parts, uncompared(in.Uncompared))
	}

	if len(parts) > 0 {
		add(KindLargeChange, LevelCareful, strings.Join(parts, "; "), nil)
	}
}

func uncompared(counts map[string]int) string {
	dirs := slices.Collect(maps.Keys(counts))
	slices.SortFunc(dirs, func(a, b string) int {
		if c := cmp.Compare(counts[b], counts[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})

	total := 0
	named := make([]string, 0, maxListed)
	for i, d := range dirs {
		total += counts[d]
		if i < maxListed {
			named = append(named, fmt.Sprintf("%s (%d)", d, counts[d]))
		}
	}
	if more := len(dirs) - len(named); more > 0 {
		named = append(named, fmt.Sprintf("%d more", more))
	}
	files := "files"
	if total == 1 {
		files = "file"
	}
	return fmt.Sprintf("Changes %d %s in folders the review does not compare: %s", total, files, strings.Join(named, ", "))
}

func (in Input) untestedCode() []string {
	var code []string
	for _, f := range in.Files {
		if f.Test {
			return nil
		}

		if f.Code && f.Status != changes.StatusDeleted {
			code = append(code, f.Path)
		}
	}

	for _, c := range in.Checks {
		if c.Result == "passed" && (testCommand.MatchString(c.Name) || testCommand.MatchString(c.Command)) {
			return nil
		}
	}

	return code
}

func (in Input) agentSignal(kind string) (Signal, bool) {
	for _, sg := range in.Agent {
		if sg.Kind != kind || strings.TrimSpace(sg.Detail) == "" {
			continue
		}

		var paths []string
		for _, p := range sg.Paths {
			if slices.ContainsFunc(in.Files, func(f File) bool { return f.Path == p }) {
				paths = appendNew(paths, p)
			}
		}

		return Signal{Kind: kind, Detail: "The agent says: " + strings.TrimSpace(sg.Detail), Paths: paths}, true
	}

	return Signal{}, false
}

func (in Input) gitMetadata(add func(kind, level, detail string, paths []string)) {
	var parts, paths []string
	if what := append(slices.Clone(in.GitChanges), in.Info...); len(what) > 0 {
		parts = append(parts, "Changes git settings or another branch: "+listed(what, ", "))
	}

	if len(in.Tampered) > 0 {
		var tampered []string
		whole := false
		for _, t := range in.Tampered {
			if t.Path == "" {
				whole = true
				continue
			}
			tampered = appendNew(tampered, t.Path)
		}

		lines := "of every file"
		if !whole {
			lines = "of " + listed(tampered, ", ")
		}
		parts = append(parts, "The repository's stored files changed during the run; the lines "+lines+" are not shown")
		paths = append(paths, tampered...)
	}

	parts = append(parts, in.Objects...)

	if len(in.Diverged) > 0 {
		parts = append(parts, "The branch holds other versions than the folder: "+listed(in.Diverged, ", "))
		paths = append(paths, in.Diverged...)
	}

	for _, n := range in.Nested {
		parts = append(parts, "Adds a nested repository: "+n+"; its files are not compared")
	}
	paths = append(paths, in.Nested...)

	if len(in.Ignored) > 0 {
		parts = append(parts, "Adds or changes files that git ignores: "+listed(in.Ignored, ", "))
		paths = append(paths, in.Ignored...)
	}

	if len(in.Staged) > 0 {
		parts = append(parts, "Changes what git commits next: "+listed(in.Staged, ", "))
		for _, p := range in.Staged {
			if p != changes.StagedAll {
				paths = append(paths, p)
			}
		}
	}

	if len(parts) > 0 {
		add(KindGitMetadata, LevelDeep, strings.Join(parts, "; "), paths)
	}
}

func counted(paths []string, one, many string) string {
	if len(paths) == 1 {
		return one + paths[0]
	}

	return fmt.Sprintf(many, len(paths)) + listed(paths, ", ")
}

func listed(items []string, sep string) string {
	if len(items) <= maxListed {
		if sep == ", " && len(items) > 1 {
			return strings.Join(items[:len(items)-1], sep) + " and " + items[len(items)-1]
		}

		return strings.Join(items, sep)
	}

	return fmt.Sprintf("%s and %d more", strings.Join(items[:maxListed], sep), len(items)-maxListed)
}

func article(kind string) string {
	if kind != "" && strings.ContainsRune("AEIOUaeiou", rune(kind[0])) {
		return "an " + kind
	}

	return "a " + kind
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}

	return append(list, s)
}

func firstPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if len(out) == MaxSignalPaths {
			break
		}
		if !signalPath(p) {
			continue
		}
		out = appendNew(out, p)
	}

	return out
}

func signalPath(p string) bool {
	return p != "" && len(p) <= maxSignalPath && utf8.ValidString(p) && !strings.ContainsRune(p, 0)
}

func clipDetail(detail string) string {
	detail = strings.TrimSpace(report.Visible(strings.ReplaceAll(strings.ToValidUTF8(detail, "�"), "\x00", "")))
	if utf8.RuneCountInString(detail) <= MaxSignalDetail {
		return detail
	}

	return string([]rune(detail)[:MaxSignalDetail-1]) + "…"
}

func levelOf(critical bool) string {
	if critical {
		return LevelDeep
	}

	return LevelCareful
}

func rank(level string) int {
	switch level {
	case LevelDeep:
		return 2
	case LevelCareful:
		return 1
	}

	return 0
}
