package runtimes

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// a zero reset time means the vendor did not say when the limit ends; a banner must open the text
type UsageLimit func(text string, now time.Time, banner bool) (resetAt time.Time, ok bool)

const maxLimitText = 4000

var (
	claudeLimit = regexp.MustCompile(`(?i)claude(?: ai)? usage limit reached|you've hit your (?:usage )?limit|` +
		`you've reached your (?:usage )?limit|(?:5-hour|weekly|opus|session|usage) limit reached`)
	claudeEpoch = regexp.MustCompile(`(?i)usage limit reached\|(\d{9,11})`)
	claudeReset = regexp.MustCompile(`(?i)resets\s+(?:(mon|tue|wed|thu|fri|sat|sun)[a-z]*\s+)?` +
		`(\d{1,2})(?::(\d{2}))?\s*(am|pm)(?:\s*\(([^)\s]+)\))?`)

	codexLimit   = regexp.MustCompile(`(?i)you've hit your usage limit|usage_limit_reached`)
	codexAfter   = regexp.MustCompile(`(?i)try again in\s+((?:\d+\s*(?:days?|hours?|minutes?|seconds?)[\s,]*(?:and\s+)?)+)`)
	codexAt      = regexp.MustCompile(`(?i)try again at\s+(\d{1,2}):(\d{2})\s*(am|pm)`)
	codexSeconds = regexp.MustCompile(`(?i)"?resets_in_seconds"?\s*:\s*(\d+)`)
	durationPart = regexp.MustCompile(`(?i)(\d+)\s*(day|hour|minute|second)`)

	geminiLimit = regexp.MustCompile(`(?i)you have exhausted your (?:daily )?(?:quota|capacity)|` +
		`quota exceeded for quota metric|usage limit reached for|reached your daily \S+ quota limit|resource_exhausted`)
	geminiReset = regexp.MustCompile(`(?i)(?:reset after|retry in)\s+((?:\d+(?:\.\d+)?(?:h|m|s|ms))+)`)

	weekdays = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday,
		"wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}
)

func claudeUsageLimit(text string, now time.Time, banner bool) (time.Time, bool) {
	text = clipLimit(text)
	if !limitFound(claudeLimit, text, banner) {
		return time.Time{}, false
	}

	if m := claudeEpoch.FindStringSubmatch(text); m != nil {
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(sec, 0).UTC(), true
	}

	m := claudeReset.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, true
	}

	loc := now.Location()
	if m[5] != "" {
		if l, err := time.LoadLocation(m[5]); err == nil {
			loc = l
		}
	}
	return nextClock(now.In(loc), m[1], m[2], m[3], m[4]), true
}

func codexUsageLimit(text string, now time.Time, banner bool) (time.Time, bool) {
	text = clipLimit(text)
	if !limitFound(codexLimit, text, banner) {
		return time.Time{}, false
	}

	if m := codexSeconds.FindStringSubmatch(text); m != nil {
		sec, _ := strconv.Atoi(m[1])
		return now.Add(time.Duration(sec) * time.Second), true
	}
	if m := codexAfter.FindStringSubmatch(text); m != nil {
		return now.Add(spokenDuration(m[1])), true
	}
	if m := codexAt.FindStringSubmatch(text); m != nil {
		return nextClock(now, "", m[1], m[2], m[3]), true
	}
	return time.Time{}, true
}

func geminiUsageLimit(text string, now time.Time, banner bool) (time.Time, bool) {
	text = clipLimit(text)
	if !limitFound(geminiLimit, text, banner) {
		return time.Time{}, false
	}

	if m := geminiReset.FindStringSubmatch(text); m != nil {
		if d, err := time.ParseDuration(m[1]); err == nil {
			return now.Add(d), true
		}
	}
	return time.Time{}, true
}

func limitFound(re *regexp.Regexp, text string, banner bool) bool {
	loc := re.FindStringIndex(text)
	if loc == nil || !banner {
		return loc != nil
	}

	return strings.IndexFunc(text[:loc[0]], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0
}

func clipLimit(text string) string {
	if len(text) > maxLimitText {
		return text[:maxLimitText]
	}
	return text
}

func spokenDuration(s string) time.Duration {
	units := map[string]time.Duration{"day": 24 * time.Hour, "hour": time.Hour, "minute": time.Minute,
		"second": time.Second}

	var d time.Duration
	for _, m := range durationPart.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		d += time.Duration(n) * units[strings.ToLower(m[2])]
	}
	return d
}

// the next moment the clock shows hour:minute (on weekday, when given), never in the past
func nextClock(now time.Time, weekday, hour, minute, ampm string) time.Time {
	h, _ := strconv.Atoi(hour)
	mi, _ := strconv.Atoi(minute)
	h %= 12
	if strings.EqualFold(ampm, "pm") {
		h += 12
	}

	at := time.Date(now.Year(), now.Month(), now.Day(), h, mi, 0, 0, now.Location())
	if wd, ok := weekdays[strings.ToLower(weekday)]; ok {
		at = at.AddDate(0, 0, (int(wd)-int(at.Weekday())+7)%7)
		if !at.After(now) {
			at = at.AddDate(0, 0, 7)
		}
		return at.UTC()
	}
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at.UTC()
}
