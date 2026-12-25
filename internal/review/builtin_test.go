package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
)

func TestClassify(t *testing.T) {
	rules, err := Parse([]byte(`
[critical]
paths = ["app/payments/**"]

[flows.pay-v2]
paths = ["app/payments/**", "src/store/cart.ts"]
`))
	require.NoError(t, err)

	tests := []struct {
		path string
		want Classes
	}{
		{"db/migrations/0003_add.sql", Classes{Flags: []string{KindMigration}, Code: true}},
		{"migrations.md", Classes{}},
		{"bun.lock", Classes{Flags: []string{KindDependency}}},
		{"package.json", Classes{Flags: []string{KindDependency}}},
		{"package.json.orig", Classes{}},
		{".github/workflows/ci.yml", Classes{Flags: []string{KindRunsCode}}},
		{"docs/.github/workflows/ci.yml", Classes{}},
		{".vscode/tasks.json", Classes{Flags: []string{KindRunsCode}}},
		{".vscode/extensions.json", Classes{}},
		{"Makefile", Classes{Flags: []string{KindRunsCode}}},
		{"Makefile.md", Classes{}},
		{"conftest.py", Classes{Flags: []string{KindRunsCode}, Code: true}},
		{"Gemfile", Classes{Flags: []string{KindDependency, KindRunsCode}}},
		{"mix.exs", Classes{Flags: []string{KindDependency, KindRunsCode}, Code: true}},
		{"CLAUDE.md", Classes{Flags: []string{KindAgentRules}}},
		{"pkg/sub/CLAUDE.md", Classes{Flags: []string{KindAgentRules}}},
		{"docs/claude.md", Classes{Flags: []string{KindAgentRules}}},
		{"docs/notes.md", Classes{}},
		{".claude/settings.json", Classes{Flags: []string{KindRunsCode, KindAgentRules}}},
		{"pkg/.claude/settings.json", Classes{Flags: []string{KindRunsCode, KindAgentRules}}},
		{".Claude/settings.json", Classes{Flags: []string{KindRunsCode, KindAgentRules}}},
		{".desklet/review.toml", Classes{Flags: []string{KindAgentRules}}},
		{".env", Classes{Flags: []string{KindSecretsRisk}}},
		{"foo_test.go", Classes{Test: true, Code: true}},
		{"src/latest.ts", Classes{Code: true}},
		{"app/payments/charge.go", Classes{Flags: []string{KindCriticalPath, KindFlowChanged}, Flows: []string{"pay-v2"}, Code: true}},
		{"src/store/cart.ts", Classes{Flags: []string{KindFlowChanged}, Flows: []string{"pay-v2"}, Code: true}},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			assert.Equal(t, tt.want, Classify(tt.path, rules))
		})
	}
}

func TestHiddenCode(t *testing.T) {
	bin := func(path, mode string) changes.File {
		return changes.File{Path: path, Status: changes.StatusModified, Binary: true, Mode: mode}
	}
	set := &changes.Set{
		Files: []changes.File{
			bin("src/index.js", "100644"),
			bin("bin/tool", "100755"),
			bin("deploy.SH", "100644"),
			bin("package.json", "100644"),
			bin("logo.png", "100644"),
			bin("bun.lockb", "100644"),
			{Path: "src/gone.js", Status: changes.StatusDeleted, Binary: true},
			{Path: "src/app.js", Status: changes.StatusModified, Mode: "100644", Added: 1},
			bin("vendor/x/lib.js", "100644"),
		},
		Tampered: []changes.Tampered{{Path: "vendor/x", Object: "abc"}},
	}

	assert.Equal(t, []string{"src/index.js", "bin/tool", "deploy.SH", "package.json"}, HiddenCode(set),
		"a binary file that may run code is flagged; images, lockfiles, deleted and tampered files are not")
}
