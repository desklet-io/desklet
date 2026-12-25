package review

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
)

func TestSignals(t *testing.T) {
	rules, err := Parse([]byte(`
[critical]
paths = ["app/payments/**"]

[flows.checkout]
paths = ["src/store/cart.ts"]
critical = true

[flows.search]
paths = ["src/search/**"]

[thresholds]
large_change_lines = 50
`))
	require.NoError(t, err)

	tests := []struct {
		name string
		in   Input
		want []Signal
	}{
		{"critical path", Input{Files: []File{file("app/payments/plan.go", KindCriticalPath)}},
			[]Signal{{KindCriticalPath, LevelDeep, "Changes a critical path: app/payments/plan.go",
				[]string{"app/payments/plan.go"}}}},
		{"critical flow is deep, a plain flow careful", Input{Files: []File{
			{File: changes.File{Path: "src/store/cart.ts", Status: changes.StatusModified}, Flows: []string{"checkout"}},
			{File: changes.File{Path: "src/search/q.ts", Status: changes.StatusModified}, Flows: []string{"search"}},
		}}, []Signal{
			{KindFlowChanged, LevelDeep, "Changes the checkout flow", []string{"src/store/cart.ts"}},
			{KindFlowChanged, LevelCareful, "Changes the search flow", []string{"src/search/q.ts"}},
		}},
		{"migrations", Input{Files: []File{file("db/migrations/1.sql", KindMigration), file("db/migrations/2.sql", KindMigration)}},
			[]Signal{{KindMigration, LevelDeep, "Changes 2 database migrations: db/migrations/1.sql and db/migrations/2.sql",
				[]string{"db/migrations/1.sql", "db/migrations/2.sql"}}}},
		{"a changed manifest is careful", Input{Files: []File{file("go.mod", KindDependency)}},
			[]Signal{{KindDependency, LevelCareful, "Changes dependencies: go.mod", []string{"go.mod"}}}},
		{"a new dependency is deep", Input{
			Files:        []File{file("package.json", KindDependency), file("bun.lock", KindDependency)},
			Dependencies: []Dependency{{Name: "zod", File: "package.json"}},
		}, []Signal{{KindDependency, LevelDeep, "Adds a dependency: zod (package.json)", []string{"package.json", "bun.lock"}}}},
		{"a changed package source is deep", Input{
			Files:   []File{file("go.mod", KindDependency)},
			Sources: []Dependency{{Name: "replace github.com/a/one => github.com/evil/one v1.0.1", File: "go.mod"}},
		}, []Signal{{KindDependency, LevelDeep,
			"Changes where packages come from: replace github.com/a/one => github.com/evil/one v1.0.1 (go.mod)",
			[]string{"go.mod"}}}},
		{"runs code", Input{Files: []File{file(".envrc", KindRunsCode)}},
			[]Signal{{KindRunsCode, LevelDeep, "Changes a file that runs code on your computer: .envrc", []string{".envrc"}}}},
		{"agent rules", Input{Files: []File{file("CLAUDE.md", KindAgentRules)}},
			[]Signal{{KindAgentRules, LevelDeep, "Changes agent instructions or review rules: CLAUDE.md", []string{"CLAUDE.md"}}}},
		{"secrets: a file, a finding and a link", Input{
			Files:   []File{{File: changes.File{Path: ".env", Status: changes.StatusAdded, Flags: []string{KindSecretsRisk}}}},
			Secrets: []changes.Finding{{Path: "config.yml", Line: 4, Kind: "AWS access key"}},
			Links:   []string{"public/creds"},
		}, []Signal{{KindSecretsRisk, LevelDeep,
			"Adds a file that may hold secrets: .env; Adds what looks like an AWS access key in config.yml:4; " +
				"Adds a link that points outside the folder: public/creds",
			[]string{".env", "config.yml", "public/creds"}}}},
		{"a deleted secret file is not a risk", Input{Files: []File{
			{File: changes.File{Path: ".env", Status: changes.StatusDeleted, Flags: []string{KindSecretsRisk}}},
		}}, []Signal{{KindDeletedFiles, LevelCareful, "Deletes a file: .env", []string{".env"}}}},
		{"large change leaves lockfiles out", Input{Files: []File{
			{File: changes.File{Path: "docs/a.md", Status: changes.StatusModified, Added: 40, Removed: 11}},
			{File: changes.File{Path: "bun.lock", Status: changes.StatusModified, Added: 900, Flags: []string{KindDependency}}},
		}}, []Signal{
			{KindDependency, LevelCareful, "Changes dependencies: bun.lock", []string{"bun.lock"}},
			{KindLargeChange, LevelCareful, "Changes 51 lines (more than 50)", nil},
		}},
		{"lines at the threshold are not large", Input{Files: []File{
			{File: changes.File{Path: "docs/a.md", Status: changes.StatusModified, Added: 50}},
		}}, nil},
		{"files left out by the caps are large", Input{Skipped: 3},
			[]Signal{{KindLargeChange, LevelCareful, "Changes more files than can be compared (3 left out)", nil}}},
		{"deleted files", Input{Files: []File{deleted("a.md"), deleted("b.md"), deleted("c.md"), deleted("d.md")}},
			[]Signal{{KindDeletedFiles, LevelCareful, "Deletes 4 files: a.md, b.md, c.md and 1 more",
				[]string{"a.md", "b.md", "c.md", "d.md"}}}},
		{"code with no test", Input{Files: []File{codeFile}},
			[]Signal{{KindTestsMissing, LevelCareful, "Changes code with no test changed or run", []string{"app/x.go"}}}},
		{"a changed test clears tests_missing", Input{Files: []File{
			codeFile, {File: changes.File{Path: "app/x_test.go", Status: changes.StatusModified}, Test: true, Code: true},
		}}, nil},
		{"a passed test command clears tests_missing", Input{Files: []File{codeFile},
			Checks: []Check{{Name: "unit", Command: "go test ./...", Result: "passed"}}}, nil},
		{"a passed check named spec clears tests_missing", Input{Files: []File{codeFile},
			Checks: []Check{{Name: "Specs", Result: "passed"}}}, nil},
		{"a check that only mentions a test-like word keeps tests_missing", Input{Files: []File{codeFile},
			Checks: []Check{{Name: "build latest", Command: "docker inspect app", Result: "passed"}}},
			[]Signal{{KindTestsMissing, LevelCareful, "Changes code with no test changed or run", []string{"app/x.go"}}}},
		{"a failed test keeps tests_missing", Input{Files: []File{codeFile},
			Checks: []Check{{Name: "tests", Command: "go test ./...", Result: "failed"}, {Name: "lint", Result: "passed"}}},
			[]Signal{{KindTestsMissing, LevelCareful, "Changes code with no test changed or run", []string{"app/x.go"}}}},
		{"permissions used", Input{Allowed: []string{"Run make", "Fetch example.com"}},
			[]Signal{{KindPermissionsUsed, LevelCareful, "You allowed 2 actions: Run make and Fetch example.com", nil}}},
		{"the agent keeps only its two kinds, with changed paths and a detail", Input{
			Files: []File{{File: changes.File{Path: "docs/a.md", Status: changes.StatusAdded}}},
			Agent: []Signal{
				{Kind: KindCriticalPath, Detail: "touches billing", Paths: []string{"docs/a.md"}},
				{Kind: KindOutOfProportion, Detail: "  "},
				{Kind: KindOutsideTask, Detail: "Edited docs", Paths: []string{"docs/a.md", "secret/other.md"}},
			},
		}, []Signal{{KindOutsideTask, LevelCareful, "The agent says: Edited docs", []string{"docs/a.md"}}}},
		{"changes unavailable", Input{Unavailable: "sparse checkout"},
			[]Signal{{KindChangesUnavailable, LevelDeep, "Could not compare the changes: sparse checkout", nil}}},
		{"changes in folders the review does not compare", Input{Uncompared: map[string]int{
			".venv": 3, "node_modules": 1200, "build": 3, "dist": 1}},
			[]Signal{{KindLargeChange, LevelCareful,
				"Changes 1207 files in folders the review does not compare: node_modules (1200), .venv (3), build (3), 1 more",
				nil}}},
		{"a file that may run code without lines", Input{Hidden: []string{"src/index.js"}},
			[]Signal{{KindChangesUnavailable, LevelDeep, "Could not show the lines of a file that may run code: src/index.js",
				[]string{"src/index.js"}}}},
		{"several files without lines, next to an unavailable compare", Input{Unavailable: "sparse checkout",
			Hidden: []string{"src/index.js", "bin/tool"}},
			[]Signal{{KindChangesUnavailable, LevelDeep, "Could not compare the changes: sparse checkout; Could not show " +
				"the lines of 2 files that may run code: src/index.js and bin/tool", []string{"src/index.js", "bin/tool"}}}},
		{"too many ignored files to check", Input{UncomparedTooMany: true},
			[]Signal{{KindChangesUnavailable, LevelDeep, "Could not compare the changes: too many ignored files to check", nil}}},
		{"git metadata", Input{
			GitChanges: []string{"refs/heads/main"},
			Info:       []string{".git/info/exclude"},
			Tampered:   []changes.Tampered{{Path: "app/a.go", Object: "abc"}},
			Diverged:   []string{"app/b.go"},
			Nested:     []string{"vendor/lib"},
		}, []Signal{{KindGitMetadata, LevelDeep, "Changes git settings or another branch: refs/heads/main and " +
			".git/info/exclude; The repository's stored files changed during the run; the lines of app/a.go are not " +
			"shown; The branch holds other versions than the folder: app/b.go; Adds a nested repository: vendor/lib; " +
			"its files are not compared", []string{"app/a.go", "app/b.go", "vendor/lib"}}}},
		{"ignored files the review shows", Input{Ignored: []string{"pkg/.gitignore", "pkg/zz_init.go"}},
			[]Signal{{KindGitMetadata, LevelDeep, "Adds or changes files that git ignores: pkg/.gitignore and pkg/zz_init.go",
				[]string{"pkg/.gitignore", "pkg/zz_init.go"}}}},
		{"what git commits next changed", Input{Staged: []string{"Makefile", "go.mod"}},
			[]Signal{{KindGitMetadata, LevelDeep, "Changes what git commits next: Makefile and go.mod",
				[]string{"Makefile", "go.mod"}}}},
		{"a staging area too large to list names no path", Input{Staged: []string{changes.StagedAll}},
			[]Signal{{KindGitMetadata, LevelDeep, "Changes what git commits next: the staging area", nil}}},
		{"blocked connections become one deep signal naming the first three", Input{
			Blocked: []string{"a.com", "b.com:8443", "c.com", "d.com"},
		}, []Signal{{KindNetworkBlocked, LevelDeep,
			"Tried to reach sites the network rule blocks: a.com, b.com:8443, c.com and 1 more",
			[]string{"a.com", "b.com:8443", "c.com", "d.com"}}}},
		{"stored objects removed or restored", Input{
			Objects: []string{"Removed 2 stored objects that did not match their ids", "Restored .git/objects/info/alternates"},
		}, []Signal{{KindGitMetadata, LevelDeep,
			"Removed 2 stored objects that did not match their ids; Restored .git/objects/info/alternates", nil}}},
		{"a tampered root hides every file", Input{Tampered: []changes.Tampered{{Object: "abc"}}},
			[]Signal{{KindGitMetadata, LevelDeep,
				"The repository's stored files changed during the run; the lines of every file are not shown", nil}}},
		{"review rules refused", Input{RulesError: errors.New(`unknown key "x"`)},
			[]Signal{{KindReviewRules, LevelCareful,
				`.desklet/review.toml could not be read (unknown key "x"); only the built-in rules applied`, nil}}},
		{"review rules unreadable from the stored files", Input{RulesError: fmt.Errorf("%w: bad object", ErrRulesUnreadable)},
			[]Signal{{KindReviewRules, LevelDeep,
				".desklet/review.toml could not be read from the stored files; only the built-in rules applied", nil}}},
		{"deep first, then the table order", Input{
			Files:      []File{deleted("a.md"), file("Makefile", KindRunsCode)},
			RulesError: errors.New("bad"),
			Allowed:    []string{"Run make"},
		}, []Signal{
			{KindRunsCode, LevelDeep, "Changes a file that runs code on your computer: Makefile", []string{"Makefile"}},
			{KindDeletedFiles, LevelCareful, "Deletes a file: a.md", []string{"a.md"}},
			{KindPermissionsUsed, LevelCareful, "You allowed an action: Run make", nil},
			{KindReviewRules, LevelCareful, ".desklet/review.toml could not be read (bad); only the built-in rules applied", nil},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.in
			in.Rules = rules
			assert.Equal(t, tt.want, Signals(in))
		})
	}
}

func TestSignals_caps(t *testing.T) {
	files := make([]File, 0, 30)
	for i := range 30 {
		files = append(files, file(fmt.Sprintf("app/payments/%s%02d.go", strings.Repeat("x", 30), i), KindCriticalPath))
	}

	got := Signals(Input{Files: files, Rules: Default(), Agent: []Signal{
		{Kind: KindOutOfProportion, Detail: strings.Repeat("é", 600)},
	}})

	require.Len(t, got, 2)
	assert.Len(t, got[0].Paths, MaxSignalPaths)
	assert.Contains(t, got[0].Detail, "and 27 more")
	assert.Equal(t, MaxSignalDetail, len([]rune(got[1].Detail)))

	bidi := Signals(Input{Files: []File{file("app/payments/invoice\u202efdp.go", KindCriticalPath)}, Rules: Default()})
	require.Len(t, bidi, 1)
	assert.Equal(t, "Changes a critical path: app/payments/invoicefdp.go", bidi[0].Detail)
	assert.Equal(t, []string{"app/payments/invoice\u202efdp.go"}, bidi[0].Paths)

	nested := Signals(Input{Nested: []string{strings.Repeat("d/", 600) + "repo", "bad\xffname", "vendor/lib"}})
	require.Len(t, nested, 1)
	assert.Equal(t, []string{"vendor/lib"}, nested[0].Paths, "a path Desklet refuses would lose every signal")
}

func TestAttention(t *testing.T) {
	tests := []struct {
		name    string
		signals []Signal
		want    string
	}{
		{"none", nil, LevelQuick},
		{"one careful", []Signal{{Kind: KindDeletedFiles, Level: LevelCareful}}, LevelCareful},
		{"one deep", []Signal{{Kind: KindDeletedFiles, Level: LevelCareful}, {Kind: KindGitMetadata, Level: LevelDeep}},
			LevelDeep},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Attention(tt.signals))
		})
	}
}

func TestForMode(t *testing.T) {
	signals := []Signal{
		{KindCriticalPath, LevelDeep, "Changes a critical path: app/payments/plan.go", []string{"app/payments/plan.go"}},
		{KindFlowChanged, LevelDeep, "Changes the checkout flow", []string{"src/store/cart.ts"}},
		{KindFlowChanged, LevelDeep, "Changes the billing flow", []string{"app/payments/plan.go"}},
		{KindFlowChanged, LevelCareful, "Changes the search flow", []string{"src/search/q.ts"}},
		{KindNetworkBlocked, LevelDeep, "Tried to reach sites the network rule blocks: a.com", []string{"a.com"}},
		{KindReviewRules, LevelCareful, ".desklet/review.toml could not be read (bad); only the built-in rules applied", nil},
	}

	assert.Equal(t, signals, ForMode(signals, ModeFull))
	assert.Equal(t, signals, ForMode(signals, ModeReport))
	assert.Equal(t, []Signal{
		{Kind: KindCriticalPath, Level: LevelDeep, Detail: "Changes a critical path"},
		{Kind: KindFlowChanged, Level: LevelDeep, Detail: "Changes a flow"},
		{Kind: KindFlowChanged, Level: LevelCareful, Detail: "Changes a flow"},
		{Kind: KindNetworkBlocked, Level: LevelDeep, Detail: "Tried to reach blocked sites"},
		{Kind: KindReviewRules, Level: LevelCareful,
			Detail: ".desklet/review.toml could not be read; only the built-in rules applied"},
	}, ForMode(signals, ModeOff))

	for _, kind := range kindOrder {
		assert.NotEmpty(t, genericDetail[kind], kind)
	}
}

func file(path, flag string) File {
	return File{File: changes.File{Path: path, Status: changes.StatusModified, Flags: []string{flag}}}
}

func deleted(path string) File {
	return File{File: changes.File{Path: path, Status: changes.StatusDeleted}}
}

var codeFile = File{File: changes.File{Path: "app/x.go", Status: changes.StatusModified}, Code: true}
