package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatcher_Match(t *testing.T) {
	tests := []struct {
		pattern string
		yes     []string
		no      []string
	}{
		{"app/payments/**", []string{"app/payments/a.go", "app/payments/x/y.go"}, []string{"app/payments", "lib/app/payments/a.go"}},
		{"**/migrations/**", []string{"migrations/1.sql", "db/migrations/1.sql", "a/b/migrations/c/d.sql"}, []string{"migrations.md"}},
		{"CLAUDE.md", []string{"CLAUDE.md", "pkg/sub/CLAUDE.md", "claude.md"}, []string{"CLAUDE.md.bak"}},
		{"*.sql", []string{"a.sql", "db/x/a.sql"}, []string{"a.sql.gz"}},
		{"config/*.yml", []string{"config/app.yml"}, []string{"config/env/app.yml", "src/config/app.yml"}},
		{"db/", []string{"db/schema.sql", "db/a/b"}, []string{"db", "src/db/schema.sql"}},
		{"[Mm]akefile", []string{"Makefile", "sub/makefile", "MAKEFILE"}, []string{"Makefile.am"}},
		{"Makefile", []string{"MAKEFILE", "Makefile.", "Makefile ", "Make\u200cfile", "Make\ufb01le"}, []string{"Makefile.bak"}},
		{".vscode/tasks.json", []string{".v\u017fcode/tasks.json", ".VSCODE/tasks.json"}, []string{".vscodex/tasks.json"}},
		{"**/.claude/**", []string{".Claude/settings.json", ".claude\u200c/settings.json", "a/.CLAUDE./x"}, []string{".claudex/a"}},
		{"docs/my notes/*.md", []string{"docs/my notes/a b.md"}, []string{"docs/my_notes/a.md"}},
		{"**", []string{"a", "a/b/c"}, nil},
		{"**/migrations/*.sql", []string{"migrations/1.sql", "x/migrations/1.sql"}, []string{"x/migrations/a/1.sql"}},
	}

	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			m, err := Compile(tt.pattern)
			require.NoError(t, err)

			for _, p := range tt.yes {
				assert.True(t, m.Match(p), p)
			}

			for _, p := range tt.no {
				assert.False(t, m.Match(p), p)
			}
		})
	}
}

func TestCompile(t *testing.T) {
	for _, pattern := range []string{"", "/abs/**", "../up", "a/../b", "a//b", "a/[b"} {
		_, err := Compile(pattern)
		assert.Error(t, err, pattern)
	}
}
