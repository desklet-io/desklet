package review

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
)

const (
	KindCriticalPath = "critical_path"
	KindFlowChanged  = "flow_changed"
	KindMigration    = "migration"
	KindDependency   = "dependency"
	KindRunsCode     = "runs_code"
	KindAgentRules   = "agent_rules"
	KindSecretsRisk  = "secrets_risk"
)

type family struct {
	name     string
	flag     string
	patterns []string
	except   []string
	match    []Matcher
	skip     []Matcher
}

var families = compileFamilies([]family{
	{name: "migration", flag: KindMigration, patterns: []string{
		"**/migrations/**", "**/migrate/**", "**/alembic/versions/**", "**/prisma/migrations/**", "**/flyway/**",
		"**/liquibase/**", "*.migration.sql",
	}},
	{name: "dependency manifests", flag: KindDependency, patterns: manifests},
	{name: "dependency lockfiles", flag: KindDependency, patterns: lockfiles},
	{name: "runs_code", flag: KindRunsCode, patterns: []string{
		".githooks/**", ".husky/**", "lefthook.yml", ".pre-commit-config.yaml",
		"**/.vscode/tasks.json", "**/.vscode/launch.json", "**/.vscode/settings.json", "*.code-workspace",
		".idea/runConfigurations/**", ".idea/workspace.xml", ".zed/tasks.json", ".zed/settings.json",
		".github/workflows/**", ".github/actions/**", ".gitlab-ci.yml", ".gitlab/**", ".circleci/**",
		"azure-pipelines.yml", "Jenkinsfile", ".buildkite/**", "bitbucket-pipelines.yml", ".travis.yml",
		"Dockerfile", "Dockerfile.*", "*.dockerfile", "docker-compose*.yml", "docker-compose*.yaml", "compose.yml",
		"compose.yaml", ".devcontainer/**",
		".envrc", ".tool-versions", "mise.toml", ".mise.toml", "flake.nix", "shell.nix",
		"Makefile", "makefile", "GNUmakefile", "*.mk", "justfile", "Justfile", "Taskfile.yml", "Rakefile", "build.rs",
		"setup.py", "gradlew", "gradlew.bat", ".mvn/**", ".cargo/config.toml", ".npmrc", ".yarnrc.yml",
		".pnpmfile.cjs", ".gitattributes", ".gitmodules", ".lfsconfig",
		"**/.claude/settings*.json", ".mcp.json", "**/.codex/config.toml",
		"conftest.py", "noxfile.py", ".cargo/config", "gradle/wrapper/gradle-wrapper.properties", "Taskfile.yaml",
		"Vagrantfile", "Containerfile", "bunfig.toml", ".yarnrc", "lefthook.yaml", ".lefthook.yml", "Gemfile",
		"Podfile", "build.gradle", "build.gradle.kts", "mix.exs", "Package.swift",
	}},
	{name: "agent_rules", flag: KindAgentRules, patterns: []string{
		"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "GEMINI.md", "**/.claude/**", "**/.codex/**", "**/.gemini/**",
		"**/.cursor/**", ".cursorrules", ".windsurfrules", ".clinerules", ".github/copilot-instructions.md",
		".mcp.json", ".desklet/**",
	}},
	{name: "secrets_risk", flag: KindSecretsRisk, patterns: []string{
		".env", ".env.*", "*.pem", "*.key", "id_rsa*", "id_ecdsa*", "id_ed25519*", "*.p12", "*.pfx", "*.keystore",
		"*.jks", ".netrc", ".pgpass", "credentials.json", "service-account*.json", "*.kdbx",
	}, except: []string{"*.example", "*.sample", "*.template", "*.dist", "*.pub"}},
	{name: "test", patterns: []string{
		"*_test.go", "*.test.*", "*.spec.*", "test_*.py", "*_test.py", "**/tests/**", "**/test/**", "**/__tests__/**",
		"**/spec/**",
	}},
	{name: "code", patterns: []string{
		"*.go", "*.ts", "*.tsx", "*.js", "*.jsx", "*.vue", "*.svelte", "*.py", "*.rb", "*.rs", "*.java", "*.kt",
		"*.swift", "*.c", "*.h", "*.cc", "*.cpp", "*.cs", "*.php", "*.ex", "*.exs", "*.scala", "*.sql",
	}},
})

var manifests = []string{
	"go.mod", "package.json", "Cargo.toml", "pyproject.toml", "requirements*.txt", "Pipfile", "Gemfile",
	"composer.json", "pom.xml", "build.gradle", "build.gradle.kts", "mix.exs", "Package.swift", "Podfile", "deno.json",
	"*.csproj", "pubspec.yaml",
}

var lockfiles = []string{
	"go.sum", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb",
	"Cargo.lock", "poetry.lock", "uv.lock", "Pipfile.lock", "Gemfile.lock", "composer.lock", "gradle.lockfile",
	"mix.lock", "Package.resolved", "Podfile.lock", "deno.lock", "packages.lock.json", "pubspec.lock",
}

var scriptExts = []string{".sh", ".bash", ".zsh", ".fish", ".ps1", ".bat", ".cmd", ".pl", ".lua", ".mjs", ".cjs", ".php"}

func MayRunCode(p, mode string) bool {
	if mode == "100755" || slices.Contains(scriptExts, strings.ToLower(filepath.Ext(p))) {
		return true
	}

	return slices.ContainsFunc(families, func(f family) bool {
		switch f.name {
		case "code", "test", "runs_code", "agent_rules", "dependency manifests":
			return f.has(p)
		default:
			return false
		}
	})
}

func HiddenCode(s *changes.Set) []string {
	var paths []string
	for _, f := range s.Files {
		if f.Binary && f.Status != changes.StatusDeleted && !s.TamperedFile(f) && MayRunCode(f.Path, f.Mode) {
			paths = append(paths, f.Path)
		}
	}

	return paths
}

type Classes struct {
	Flags []string
	Flows []string
	Test  bool
	Code  bool
}

func Classify(path string, rules Rules) Classes {
	var c Classes

	if matchAny(rules.Critical, path) {
		c.Flags = append(c.Flags, KindCriticalPath)
	}

	for _, fl := range rules.Flows {
		if matchAny(fl.Paths, path) {
			c.Flows = append(c.Flows, fl.Name)
		}
	}

	if len(c.Flows) > 0 {
		c.Flags = append(c.Flags, KindFlowChanged)
	}

	for _, f := range families {
		if !f.has(path) {
			continue
		}

		switch f.name {
		case "test":
			c.Test = true
		case "code":
			c.Code = true
		default:
			if !slices.Contains(c.Flags, f.flag) {
				c.Flags = append(c.Flags, f.flag)
			}
		}
	}

	return c
}

func (f family) has(path string) bool {
	return matchAny(f.match, path) && !matchAny(f.skip, path)
}

func matchAny(ms []Matcher, path string) bool {
	return slices.ContainsFunc(ms, func(m Matcher) bool { return m.Match(path) })
}

func compileFamilies(fs []family) []family {
	for i := range fs {
		fs[i].match = mustCompileAll(fs[i].patterns)
		fs[i].skip = mustCompileAll(fs[i].except)
	}

	return fs
}

func mustCompileAll(patterns []string) []Matcher {
	ms, err := compileAll(patterns)
	if err != nil {
		panic(err)
	}

	return ms
}
