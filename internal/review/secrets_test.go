package review

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var (
	fakeAWS       = "AKIA" + strings.Repeat("Q", 16)
	fakeGitHub    = "gh" + "p_" + strings.Repeat("a1", 18)
	fakeGitHubPAT = "github_" + "pat_" + strings.Repeat("b2", 31)
	fakeSlack     = "xox" + "b-" + strings.Repeat("12ab", 4)
	fakeAnthropic = "sk-" + "ant-" + strings.Repeat("c3", 12)
	fakeOpenAI    = "sk-" + "proj-" + strings.Repeat("d4", 12)
	fakeGoogle    = "AI" + "za" + strings.Repeat("e5f", 11) + "gh"
	fakeStripe    = "sk_" + "live_" + strings.Repeat("g6", 12)
	fakeKeyBody   = "TUlJRXZRSUJBREFOQmdrcWhraUc5dzBCQVFFRkFBU0NCS2N3Z2dTakFnRUFBb0lCQVFD"
)

func TestSecretFile(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{".env", true},
		{"app/.env.local", true},
		{".env.example", false},
		{".Env.Example", false},
		{"id_ed25519", true},
		{"id_ed25519.pub", false},
		{"certs/server.pem", true},
		{"config.yml", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			assert.Equal(t, tt.want, SecretFile(tt.path))
		})
	}
}

func TestScanAdded_Redact(t *testing.T) {
	tests := []struct {
		kind, line, redacted string
	}{
		{"AWS access key", "aws_id: " + fakeAWS, "aws_id: AKIA[redacted]"},
		{"GitHub token", "GH=" + fakeGitHub, "GH=ghp_[redacted]"},
		{"GitHub token", "GH=" + fakeGitHubPAT, "GH=gith[redacted]"},
		{"Slack token", "hook " + fakeSlack + " end", "hook xoxb[redacted] end"},
		{"Anthropic key", "key " + fakeAnthropic, "key sk-a[redacted]"},
		{"OpenAI key", "key " + fakeOpenAI, "key sk-p[redacted]"},
		{"Google API key", "maps " + fakeGoogle, "maps AIza[redacted]"},
		{"Stripe key", "pay " + fakeStripe, "pay sk_l[redacted]"},
		{"assigned secret", `password = "hunter2hunter2"`, `password = "hunt[redacted]"`},
		{"assigned secret", `api-key: 'abcdefghijkl'`, `api-key: 'abcd[redacted]'`},
		{"assigned secret", `OPENAI_API_KEY = "abcdefghijkl"`, `OPENAI_API_KEY = "abcd[redacted]"`},
		{"assigned secret", `client_secret: "abcdefghijkl"`, `client_secret: "abcd[redacted]"`},
		{KindPrivateKey, "-----BEGIN OPENSSH PRIVATE KEY-----", "[redacted private key]"},
		{KindPrivateKey, "-----BEGIN PGP PRIVATE KEY BLOCK-----", "[redacted private key]"},
	}

	for _, tt := range tests {
		t.Run(tt.kind+" "+tt.redacted, func(t *testing.T) {
			assert.Equal(t, []Finding{{Line: 7, Kind: tt.kind}}, ScanAdded([]Line{{N: 7, Text: tt.line}}))
			assert.Equal(t, tt.redacted, Redact(tt.line))
		})
	}
}

func TestScanAdded(t *testing.T) {
	t.Run("one finding for a key that two patterns match", func(t *testing.T) {
		got := ScanAdded([]Line{{N: 3, Text: `token = "` + fakeAnthropic + `"`}})
		assert.Equal(t, []Finding{{Line: 3, Kind: "Anthropic key"}}, got)
	})

	t.Run("a long base64 line without a keyword", func(t *testing.T) {
		line := strings.Repeat("QWxhZGRpbjpvcGVuIHNlc2FtZQ", 8)
		assert.Empty(t, ScanAdded([]Line{{N: 1, Text: line}}))
		assert.Equal(t, line, Redact(line))
	})

	t.Run("a long line of keys that two patterns match", func(t *testing.T) {
		line := strings.Repeat(fakeAnthropic+" ", 5000) + fakeOpenAI
		got := ScanAdded([]Line{{N: 1, Text: line}})
		assert.Equal(t, []Finding{{Line: 1, Kind: "Anthropic key"}, {Line: 1, Kind: "OpenAI key"}}, got)
	})
}

func TestRedact_privateKeyBlock(t *testing.T) {
	text := "before\n-----BEGIN RSA PRIVATE KEY-----\n" + fakeKeyBody + "\n-----END RSA PRIVATE KEY-----\nafter"
	assert.Equal(t, "before\n[redacted private key]\nafter", Redact(text))

	clipped := "out: -----BEGIN PRIVATE KEY-----\n" + fakeKeyBody
	assert.Equal(t, "out: [redacted private key]", Redact(clipped))
}

func TestRedactPatchLines(t *testing.T) {
	lines := make([]string, 0, 37)
	lines = append(lines, " context "+fakeAWS, "-old "+fakeAWS, "+-----BEGIN OPENSSH PRIVATE KEY-----")
	for range 30 {
		lines = append(lines, "+"+fakeKeyBody)
	}
	lines = append(lines, "+-----END OPENSSH PRIVATE KEY-----", "+next line", "+new "+fakeSlack, "")

	got := RedactPatchLines(lines)

	assert.Len(t, got, len(lines), "every line stays, so the hunk counts hold")
	assert.Equal(t, " context AKIA[redacted]", got[0], "context lines are uploaded too")
	assert.Equal(t, "-old AKIA[redacted]", got[1])
	for i := 2; i <= 33; i++ {
		assert.Equal(t, "+[redacted private key]", got[i])
	}
	assert.Equal(t, []string{"+next line", "+new xoxb[redacted]", ""}, got[34:])
	assert.NotContains(t, strings.Join(got, "\n"), fakeKeyBody)

	context := RedactPatchLines([]string{" -----BEGIN RSA PRIVATE KEY-----", " " + fakeKeyBody, "+" + fakeKeyBody,
		"-" + fakeKeyBody, " -----END RSA PRIVATE KEY-----", " after"})
	assert.Equal(t, []string{" [redacted private key]", " [redacted private key]", "+[redacted private key]",
		"-[redacted private key]", " [redacted private key]", " after"}, context, "a key block that starts in context")

	body := RedactPatchLines([]string{" x := 1", " " + fakeKeyBody, "-" + fakeKeyBody, "+" + fakeKeyBody, " c2hvcnQ=",
		" -----END RSA PRIVATE KEY-----", "@@ -40,3 +40,3 @@", " " + fakeKeyBody, "+abc", " " + fakeKeyBody[:20], " `"})
	assert.Equal(t, []string{" x := 1", " [redacted private key]", "-[redacted private key]", "+[redacted private key]",
		" [redacted private key]", " -----END RSA PRIVATE KEY-----", "@@ -40,3 +40,3 @@", " [redacted private key]",
		"+[redacted private key]", " [redacted private key]", " `"}, body, "a hunk that cuts into a key below its BEGIN")

	yaml := RedactPatchLines([]string{"   " + fakeKeyBody, "+\t" + fakeKeyBody + " \t", "   -----END PRIVATE KEY-----"})
	assert.Equal(t, []string{" [redacted private key]", "+[redacted private key]", "   -----END PRIVATE KEY-----"}, yaml,
		"an indented key body below its BEGIN")

	spaced := fakeKeyBody[:20] + " " + fakeKeyBody[20:40] + "\t" + fakeKeyBody[40:]
	gap := RedactPatchLines([]string{" " + fakeKeyBody, "+" + spaced, " " + fakeKeyBody, " }"})
	assert.Equal(t, []string{" [redacted private key]", "+[redacted private key]", " [redacted private key]", " }"}, gap,
		"a key body line with inner blanks, which PEM decoders accept")

	spacedOnly := RedactPatchLines([]string{" " + spaced, "+" + spaced, " }"})
	assert.Equal(t, []string{" [redacted private key]", "+[redacted private key]", " }"}, spacedOnly,
		"a key body cut before END where every line has inner blanks")

	prose := " this line of prose has no punctuation at all and is long enough to look wide"
	assert.Equal(t, []string{prose}, RedactPatchLines([]string{prose}), "prose is not a key body")

	short := RedactPatchLines([]string{" c2hvcnQ=", "+abc", " }"})
	assert.Equal(t, []string{" c2hvcnQ=", "+abc", " }"}, short, "short base64-like lines stay")
}
