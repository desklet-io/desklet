package runtimes

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/netproxy"
)

func TestPrivacy_destinations(t *testing.T) {
	t.Parallel()

	documented := privacyDomains(t)

	known := []string{"desklet.io", "desklet.page", NPMRegistry}
	for _, d := range known {
		assert.Contains(t, documented, d)
	}
	testOnly := extraSpecs()
	for _, s := range Builtin() {
		if slices.ContainsFunc(testOnly, func(e Spec) bool { return e.ID == s.ID }) {
			continue
		}

		if s.Vendor != nil {
			u, err := url.Parse(s.Vendor.Upstream)
			require.NoError(t, err)
			assert.Contains(t, documented, u.Host, "%s's vendor is missing from PRIVACY.md", s.Name)
			known = append(known, u.Host)
		}
		if s.ChatGPT != nil {
			for _, raw := range []string{s.ChatGPT.Upstream, s.ChatGPT.TokenURL} {
				u, err := url.Parse(raw)
				require.NoError(t, err)
				assert.Contains(t, documented, u.Host, "%s's ChatGPT channel is missing from PRIVACY.md", s.Name)
				known = append(known, u.Host)
			}
		}
		for _, d := range s.ExtraDomains {
			assert.Contains(t, documented, d, "%s's extra domain is missing from PRIVACY.md", s.Name)
			known = append(known, d)
		}
	}

	registries, err := netproxy.RuleFor(netproxy.NetworkRegistries, nil)
	require.NoError(t, err)
	known = append(known, registries.Domains...)

	for _, d := range documented {
		assert.True(t, slices.Contains(known, d), "PRIVACY.md lists %s, which no code connects to", d)
	}
}

var privacyTicked = regexp.MustCompile("`([^`]+)`")

func privacyDomains(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../../PRIVACY.md")
	require.NoError(t, err)

	_, section, ok := strings.Cut(string(data), "\n## Where they connect\n")
	require.True(t, ok, "PRIVACY.md has no destinations section")
	section, _, _ = strings.Cut(section, "\n## ")

	var out []string
	for line := range strings.Lines(section) {
		cells := strings.Split(line, "|")
		if len(cells) < 3 || !strings.HasPrefix(line, "|") {
			continue
		}
		for _, m := range privacyTicked.FindAllStringSubmatch(cells[1], -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	require.NotEmpty(t, out)
	return out
}
