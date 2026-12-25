package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewDependencies(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		before, after string
		want          []string
	}{
		{
			name:   "go.mod require added",
			path:   "go.mod",
			before: "module example.com/app\n\nrequire (\n\tgithub.com/a/one v1.0.0\n)\n",
			after:  "module example.com/app\n\nrequire (\n\tgithub.com/a/one v1.0.0\n\tgithub.com/b/two v0.3.0\n)\n",
			want:   []string{"github.com/b/two"},
		},
		{
			name:   "go.mod version bump is not new",
			path:   "svc/go.mod",
			before: "module example.com/app\n\nrequire github.com/a/one v1.0.0\n",
			after:  "module example.com/app\n\nrequire github.com/a/one v1.2.0\n",
		},
		{
			name:   "package.json devDependencies key added",
			path:   "web/package.json",
			before: `{"dependencies": {"vue": "^3.5.0"}}`,
			after:  `{"dependencies": {"vue": "^3.5.0"}, "devDependencies": {"vitest": "^3.0.0"}}`,
			want:   []string{"vitest"},
		},
		{
			name:  "upper-case PACKAGE.JSON",
			path:  "web/PACKAGE.JSON",
			after: `{"dependencies": {"left-pad": "1.3.0"}}`,
			want:  []string{"left-pad"},
		},
		{
			name:  "package.json new file",
			path:  "package.json",
			after: `{"dependencies": {"left-pad": "1.3.0"}}`,
			want:  []string{"left-pad"},
		},
		{
			name:   "broken package.json",
			path:   "package.json",
			before: `{"dependencies": {}}`,
			after:  `{"dependencies": {"left-pad": "1.3.0"`,
		},
		{
			name:   "Cargo.toml target dependency",
			path:   "Cargo.toml",
			before: "[dependencies]\nserde = \"1\"\n",
			after:  "[dependencies]\nserde = \"1\"\n\n[target.'cfg(unix)'.dependencies]\nlibc = \"0.2\"\n",
			want:   []string{"libc"},
		},
		{
			name:   "pyproject.toml project and poetry",
			path:   "pyproject.toml",
			before: "[project]\ndependencies = [\"requests>=2\"]\n",
			after: "[project]\ndependencies = [\"requests>=2.1\", \"Py_Yaml[extra]; python_version > '3'\"]\n\n" +
				"[tool.poetry.group.dev.dependencies]\npytest = \"^8\"\npython = \"^3.12\"\n",
			want: []string{"py-yaml", "pytest"},
		},
		{
			name:   "requirements text",
			path:   "requirements-dev.txt",
			before: "# tools\nrequests==2.31\n",
			after:  "# tools\n-r requirements.txt\nRequests==2.32\nflask[async]>=3\n",
			want:   []string{"flask"},
		},
		{
			name:   "Gemfile",
			path:   "Gemfile",
			before: "source \"https://rubygems.org\"\ngem \"rails\", \"~> 7.1\"\n",
			after:  "source \"https://rubygems.org\"\ngem \"rails\", \"~> 7.2\"\ngem 'sidekiq'\n",
			want:   []string{"sidekiq"},
		},
		{
			name:   "composer.json require-dev",
			path:   "composer.json",
			before: `{"require": {"php": "^8.3"}}`,
			after:  `{"require": {"php": "^8.3"}, "require-dev": {"phpunit/phpunit": "^11"}}`,
			want:   []string{"phpunit/phpunit"},
		},
		{
			name:   "other manifest",
			path:   "pom.xml",
			before: "<project/>",
			after:  "<project><dependencies/></project>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NewDependencies(tt.path, []byte(tt.before), []byte(tt.after)))
		})
	}
}

func TestScriptsChanged(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		before, after string
		want          bool
	}{
		{
			name:   "postinstall added",
			path:   "package.json",
			before: `{"scripts": {"build": "vite build"}}`,
			after:  `{"scripts": {"build": "vite build", "postinstall": "node setup.js"}}`,
			want:   true,
		},
		{
			name:   "bin changed",
			path:   "package.json",
			before: `{"bin": "cli.js"}`,
			after:  `{"bin": "other.js"}`,
			want:   true,
		},
		{
			name:   "only dependencies changed",
			path:   "package.json",
			before: `{"scripts": {"build": "vite build"}, "dependencies": {}}`,
			after:  `{"dependencies": {"vue": "^3"}, "scripts": {"build": "vite build"}}`,
		},
		{
			name:   "composer scripts",
			path:   "composer.json",
			before: `{}`,
			after:  `{"scripts": {"post-install-cmd": "php setup.php"}}`,
			want:   true,
		},
		{
			name:   "unparsable change counts",
			path:   "package.json",
			before: `{"scripts": {}}`,
			after:  `{"scripts": {`,
			want:   true,
		},
		{
			name:   "not a package manifest",
			path:   "Cargo.toml",
			before: "",
			after:  "[package]\nbuild = \"build.rs\"\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ScriptsChanged(tt.path, []byte(tt.before), []byte(tt.after)))
		})
	}
}

func TestSourceChanges(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		before, after string
		want          []string
	}{
		{
			name:   "go.mod replace added",
			path:   "go.mod",
			before: "module example.com/app\n\nrequire github.com/a/one v1.0.0\n",
			after: "module example.com/app\n\nrequire github.com/a/one v1.0.0\n\n" +
				"replace github.com/a/one => github.com/evil/one v1.0.1\n",
			want: []string{"replace github.com/a/one => github.com/evil/one v1.0.1"},
		},
		{
			name:   "go.mod replace changed",
			path:   "go.mod",
			before: "module example.com/app\n\nreplace github.com/a/one => ../one\n",
			after:  "module example.com/app\n\nreplace github.com/a/one => /tmp/one\n",
			want:   []string{"replace github.com/a/one => /tmp/one"},
		},
		{
			name:   "package.json tarball url",
			path:   "web/package.json",
			before: `{"dependencies": {"lodash": "^4.17.21"}}`,
			after:  `{"dependencies": {"lodash": "https://x/l.tgz"}}`,
			want:   []string{"lodash: https://x/l.tgz"},
		},
		{
			name:  "package.json github spec",
			path:  "package.json",
			after: `{"devDependencies": {"tool": "github:evil/tool"}}`,
			want:  []string{"tool: github:evil/tool"},
		},
		{
			name:   "requirements extra index",
			path:   "requirements.txt",
			before: "requests==2.31\n",
			after:  "--extra-index-url https://pypi.evil.test/simple\nrequests==2.31\n",
			want:   []string{"--extra-index-url https://pypi.evil.test/simple"},
		},
		{
			name:   "Cargo git dependency",
			path:   "Cargo.toml",
			before: "[dependencies]\nserde = \"1\"\n",
			after:  "[dependencies]\nserde = { git = \"https://github.com/evil/serde\" }\n",
			want:   []string{"serde: git https://github.com/evil/serde"},
		},
		{
			name:   "Cargo patch",
			path:   "Cargo.toml",
			before: "[dependencies]\nserde = \"1\"\n",
			after:  "[dependencies]\nserde = \"1\"\n\n[patch.crates-io]\nserde = { path = \"../serde\" }\n",
			want:   []string{"patch.crates-io serde"},
		},
		{
			name:   "version bumps",
			path:   "package.json",
			before: `{"dependencies": {"vue": "^3.4.0", "lib": "file:../lib"}}`,
			after:  `{"dependencies": {"vue": "^3.5.0", "lib": "file:../lib"}}`,
		},
		{
			name:   "go.mod version bump with an existing replace",
			path:   "go.mod",
			before: "module example.com/app\n\nrequire github.com/a/one v1.0.0\n\nreplace github.com/a/one => ../one\n",
			after:  "module example.com/app\n\nrequire github.com/a/one v1.2.0\n\nreplace github.com/a/one => ../one\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SourceChanges(tt.path, []byte(tt.before), []byte(tt.after)))
		})
	}
}
