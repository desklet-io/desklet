package runtimes

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestUsageLimit(t *testing.T) {
	t.Parallel()

	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zone data")
	}
	now := time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC)

	tests := []struct {
		name      string
		limit     UsageLimit
		text      string
		wantOK    bool
		wantReset time.Time
	}{
		{"claude: the epoch form", claudeUsageLimit, "Claude AI usage limit reached|1795860000", true,
			time.Unix(1795860000, 0).UTC()},
		{"claude: a reset hour in the person's zone", claudeUsageLimit,
			"You've hit your limit · resets 3pm (Europe/Berlin)", true,
			time.Date(2026, 11, 28, 15, 0, 0, 0, berlin).UTC()},
		{"claude: an hour already past today is tomorrow", claudeUsageLimit, "5-hour limit reached ∙ resets 9:30am",
			true, time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)},
		{"claude: a weekly limit names the day", claudeUsageLimit, "Weekly limit reached ∙ resets Mon 9am", true,
			time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)},
		{"claude: no reset time", claudeUsageLimit, "You've reached your usage limit.", true, time.Time{}},
		{"claude: a rate limit to wait out is not a usage limit", claudeUsageLimit,
			"API Error: 429 rate_limit_error: Number of request tokens has exceeded your per-minute rate limit", false,
			time.Time{}},
		{"codex: try again in a spoken duration", codexUsageLimit,
			"You've hit your usage limit. Upgrade to Pro (https://openai.com/chatgpt/pricing) or try again in " +
				"1 day 2 hours 5 minutes.", true, now.Add(26*time.Hour + 5*time.Minute)},
		{"codex: try again at a clock time", codexUsageLimit, "You've hit your usage limit. Try again at 11:15 PM.",
			true, time.Date(2026, 11, 28, 23, 15, 0, 0, time.UTC)},
		{"codex: the structured error", codexUsageLimit,
			`{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":600}`, true,
			now.Add(10 * time.Minute)},
		{"codex: an ordinary error", codexUsageLimit, "stream disconnected before completion", false, time.Time{}},
		{"gemini: the quota resets after a duration", geminiUsageLimit,
			"You have exhausted your daily quota on this model. Your quota will reset after 2h47m3s.", true,
			now.Add(2*time.Hour + 47*time.Minute + 3*time.Second)},
		{"gemini: the API quota error", geminiUsageLimit,
			"[429] RESOURCE_EXHAUSTED: Quota exceeded for quota metric 'Generate Content API requests per day'", true,
			time.Time{}},
		{"gemini: an ordinary error", geminiUsageLimit, "[500] INTERNAL: An internal error has occurred", false,
			time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reset, ok := tt.limit(tt.text, now, false)
			assert.Equal(t, tt.wantOK, ok)
			assert.True(t, tt.wantReset.Equal(reset), "want %v, got %v", tt.wantReset, reset)
		})
	}
}

func TestUsageLimit_banner(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC)
	tests := []struct {
		name   string
		text   string
		wantOK bool
	}{
		{"a marked banner", "**5-hour limit reached** ∙ resets 9:30am", true},
		{"the agent's report that mentions a limit", "Done: the API now answers usage limit reached after 100 calls.",
			false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := claudeUsageLimit(tt.text, now, true)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}
