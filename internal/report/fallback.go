package report

import "fmt"

const unavailable = "Summary unavailable."

func Fallback(f Facts, lastMessage, stop string) Report {
	outcome := OutcomeDone
	if stop == "max_tokens" || stop == "max_turn_requests" {
		outcome = OutcomePartial
	}

	summary := unavailable
	if msg := clean(lastMessage); msg != "" {
		summary = cut(unavailable+" "+msg, maxText)
	}

	added, removed := 0, 0
	for _, file := range f.Files {
		added += file.Added
		removed += file.Removed
	}

	files := "files"
	if len(f.Files) == 1 {
		files = "file"
	}

	return Report{
		Schema:  Schema,
		Asked:   asked(f),
		Outcome: outcome,
		Summary: summary,
		Changes: Changes{
			Overview: fmt.Sprintf("%d %s changed, +%d −%d.", len(f.Files), files, added, removed),
			Files:    f.Files,
		},
		Attention: Attention{Level: f.Attention, Signals: f.Signals},
	}
}

func asked(f Facts) string {
	text := clean(f.Title)
	if instruction := clean(f.Instruction); instruction != "" {
		text += "\n\n" + instruction
	}

	return cut(text, maxText)
}
