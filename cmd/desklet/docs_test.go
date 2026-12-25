package main

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/cli"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const repoRoot = "../.."

const repoURL = "https://github.com/desklet-io/desklet"

var (
	mdLink    = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	mdHeading = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*\s*$`)
)

func TestDocs_links(t *testing.T) {
	files := docFiles(t)
	require.NotEmpty(t, files)

	for _, file := range files {
		md := readDoc(t, file)
		for _, target := range docLinks(md) {
			linked, fragment, ok := resolveLink(file, target)
			if !ok {
				continue
			}

			if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(linked))); err != nil {
				t.Errorf("%s: %s points to a missing file", file, target)
				continue
			}

			if fragment == "" || !strings.HasSuffix(linked, ".md") {
				continue
			}
			assert.True(t, headingSlugs(readDoc(t, linked))[fragment], "%s: %s has no heading #%s", file, target, fragment)
		}
	}
}

func TestDocs_externalAnchors(t *testing.T) {
	tests := []struct {
		name   string
		file   string
		anchor string
	}{
		{name: "the install section", file: "README.md", anchor: "installation"},
		{name: "install.sh", file: "README.md", anchor: "verifying-a-download"},
		{name: "install.sh action needed and the app's first steps", file: "README.md", anchor: "check-the-install"},
		{name: "web app settings", file: "README.md", anchor: "update-required"},
		{name: "desklet.io safety guide", file: "SECURITY.md", anchor: "threat-model"},
		{name: "product docs/mcp.md", file: "docs/agents.md", anchor: "local-mcp-stdio"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.True(t, headingSlugs(readDoc(t, tt.file))[tt.anchor], "%s has no heading #%s", tt.file, tt.anchor)
		})
	}
}

func TestDocs_commandsParse(t *testing.T) {
	for _, file := range docFiles(t) {
		if file == "docs/protocol.md" || file == "skills/desklet/SKILL.md" {
			continue
		}
		for _, line := range commandLines(withoutTables(readDoc(t, file))) {
			assert.NoError(t, parseCommand(line), "%s: %s", file, line)
		}
	}
}

func TestDocs_listsEveryCommand(t *testing.T) {
	var opts cli.Options
	var common cli.Common
	parser := cli.NewParser(&opts, &common)

	t.Run("top-level commands in docs/commands.md", func(t *testing.T) {
		md := readDoc(t, "docs/commands.md")
		for _, cmd := range parser.Commands() {
			if cmd.Hidden {
				continue
			}
			assert.True(t, strings.Contains(md, "desklet "+cmd.Name), "docs/commands.md never names desklet %s", cmd.Name)
		}
	})

	t.Run("host commands in docs/host.md", func(t *testing.T) {
		md := readDoc(t, "docs/host.md")
		host := parser.Find("host")
		require.NotNil(t, host)
		for _, cmd := range host.Commands() {
			if cmd.Hidden {
				continue
			}
			assert.True(t, strings.Contains(md, "desklet host "+cmd.Name), "docs/host.md never names desklet host %s", cmd.Name)
			for _, sub := range cmd.Commands() {
				name := "desklet host " + cmd.Name + " " + sub.Name
				if !sub.Hidden {
					assert.True(t, strings.Contains(md, name), "docs/host.md never names %s", name)
				}
			}
		}
	})
}

func TestDocs_appArmorProfiles(t *testing.T) {
	script := trimLines(readDoc(t, ".github/actions/bubblewrap/setup.sh"))
	for _, file := range []string{"docs/host.md", "docs/server.md"} {
		lines := strings.Split(readDoc(t, file), "\n")
		start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "printf 'abi <abi/") })
		require.NotEqual(t, -1, start, "%s gives no AppArmor profile", file)
		n := slices.IndexFunc(lines[start:], func(l string) bool { return strings.HasPrefix(l, "sudo apparmor_parser -r ") })
		require.NotEqual(t, -1, n, "%s does not load its AppArmor profile", file)

		block := trimLines(strings.Join(lines[start:start+n+1], "\n"))
		assert.Contains(t, script, block, "%s: CI loads another AppArmor profile than the page gives", file)
	}

	for _, command := range sandbox.AppArmorCommands() {
		assert.Contains(t, strings.ReplaceAll(script, " \\\n| ", " | "), command, "setup prints another AppArmor profile than CI loads")
	}
}

func TestDocs_composeInReadme(t *testing.T) {
	_, block, ok := strings.Cut(readDoc(t, "README.md"), "```yaml\n")
	require.True(t, ok, "README.md shows no docker-compose.yml")
	block, _, ok = strings.Cut(block, "```\n")
	require.True(t, ok, "README.md's yaml block is not closed")

	assert.Equal(t, readDoc(t, "docker-compose.yml"), block, "README.md shows another docker-compose.yml than the file")
}

func trimLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return strings.Join(lines, "\n")
}

func TestDocs_githubSlug(t *testing.T) {
	tests := []struct {
		heading string
		want    string
	}{
		{heading: "Local MCP (stdio)", want: "local-mcp-stdio"},
		{heading: "Do and don't", want: "do-and-dont"},
		{heading: "`desklet mcp`", want: "desklet-mcp"},
		{heading: "Security, privacy and contributing", want: "security-privacy-and-contributing"},
		{heading: "Host → review", want: "host--review"},
		{heading: "Go 1.27.1+ and snake_case", want: "go-1271-and-snake_case"},
	}

	for _, tt := range tests {
		t.Run(tt.heading, func(t *testing.T) {
			assert.Equal(t, tt.want, githubSlug(tt.heading))
		})
	}
}

func TestDocs_headingSlugs(t *testing.T) {
	md := "# Codex\r\n#### Keep it safe\r\n```sh\r\n# not a heading\r\n```\r\n#### Keep it safe\r\n#### Keep it safe\r\n"

	assert.Equal(t, map[string]bool{"codex": true, "keep-it-safe": true, "keep-it-safe-1": true, "keep-it-safe-2": true},
		headingSlugs(md))
}

func docFiles(t *testing.T) []string {
	t.Helper()

	docs, err := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	require.NoError(t, err)

	files := make([]string, 0, len(docs)+6)
	files = append(files, "README.md", "SECURITY.md", "PRIVACY.md", "CONTRIBUTING.md", "TRADEMARKS.md", "skills/desklet/SKILL.md")
	for _, doc := range docs {
		files = append(files, "docs/"+filepath.Base(doc))
	}
	return files
}

// withoutTables keeps the examples: table rows in the docs show syntax with placeholders such as N and <path>.
func withoutTables(md string) string {
	var lines []string
	for line := range strings.SplitSeq(md, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func readDoc(t *testing.T, file string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(file)))
	require.NoError(t, err)
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// proseLines drops fenced blocks so commented shell lines and sample links are not read as headings or links.
func proseLines(md string) []string {
	var lines []string
	fence := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case fence != "" && strings.HasPrefix(trimmed, fence):
			fence = ""
		case fence != "":
		case strings.HasPrefix(trimmed, "```"):
			fence = "```"
		case strings.HasPrefix(trimmed, "~~~"):
			fence = "~~~"
		default:
			lines = append(lines, line)
		}
	}
	return lines
}

func docLinks(md string) []string {
	var links []string
	for _, line := range proseLines(md) {
		for _, m := range mdLink.FindAllStringSubmatch(codeSpan.ReplaceAllString(line, ""), -1) {
			links = append(links, m[1])
		}
	}
	return links
}

func resolveLink(file, target string) (linked, fragment string, ok bool) {
	switch {
	case strings.HasPrefix(target, "mailto:"):
		return "", "", false
	case strings.HasPrefix(target, repoURL+"#"):
		return "README.md", strings.TrimPrefix(target, repoURL+"#"), true
	case strings.HasPrefix(target, repoURL+"/blob/master/"):
		target = "/" + strings.TrimPrefix(target, repoURL+"/blob/master/")
	case strings.Contains(target, "://"):
		return "", "", false
	}

	target, fragment, _ = strings.Cut(target, "#")
	switch {
	case target == "":
		return file, fragment, true
	case strings.HasPrefix(target, "/"):
		return path.Clean(strings.TrimPrefix(target, "/")), fragment, true
	default:
		return path.Join(path.Dir(file), target), fragment, true
	}
}

func headingSlugs(md string) map[string]bool {
	slugs := map[string]bool{}
	seen := map[string]int{}
	for _, line := range proseLines(md) {
		m := mdHeading.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		slug := githubSlug(m[1])
		if n := seen[slug]; n > 0 {
			slugs[slug+"-"+strconv.Itoa(n)] = true
		} else {
			slugs[slug] = true
		}
		seen[slug]++
	}
	return slugs
}

func githubSlug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
