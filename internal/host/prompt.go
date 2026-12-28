package host

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/review"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	modeRead = "read"

	promptFrom   = "A task from %s. Task id: %s; pass it as task_id to set_status and post_message."
	promptQuoted = "Text people wrote is indented under the line that names its author."
	promptTitle  = "Title:"
	promptInstr  = "Instruction:"
	promptQueue  = "Queue %q instruction:"
	promptInputs = "Inputs: %s (open each with get_item)"
	promptRefs   = "Reference items: %s"
	promptAppend = "Your result is the files you change or create in your working folder, and your reply. Put an item " +
		"on the desk with put_item only when the task or its queue asks for one: it becomes one of this task's " +
		"results. Never put a note that sums up your work."
	promptRead = "You can read the desk but not add to it: give your result in your reply."
	promptAsk  = `Ask with post_message kind "question" only when you need the user's input, with everything ` +
		"you need in that one question, then end your turn; the reply comes as the next message. " +
		"End your turn when the task is done."
	promptCheck = "Before you start, check that you can open what the task needs: its links, items and files. " +
		"When something is blocked or missing, don't retry it or work around the block: ask, naming what you " +
		"couldn't open and what the person can do, such as paste the text or attach the file."
	promptSandbox  = "You run in a sandbox on the person's computer: you can change files only in your working folder."
	promptNetModel = "Your connections reach only your model and Desklet: your own downloads and web fetches are " +
		"blocked, whatever the tool. Open a web page with Desklet's read_page."
	promptNetPackage = "Your connections reach only your model, Desklet and the package registries (npm, PyPI, Go " +
		"modules, crates.io, RubyGems, Maven, GitHub downloads): your other downloads and web fetches are blocked, " +
		"whatever the tool. Open a web page with Desklet's read_page."
	promptNetOpen    = "Your connections reach public internet addresses, but not this computer's local network."
	promptHidden     = "These folders on the person's computer are hidden from you, so their programs don't run here:"
	promptHiddenAdd  = "  allowed with: %s"
	promptHiddenNo   = "  can't be allowed"
	promptHiddenShim = "  works only from the person's own terminal"
	promptHiddenAsk  = "When the task needs one of these programs (to build, lint, test or run something), don't skip " +
		`the step or work around it: ask with post_message kind "question". Name the program and why you need it, ` +
		"put the folder's command alone in a code block, and say that it lets every agent on this computer read " +
		"that folder, read-only, that files named like credentials (.npmrc, .netrc, …) stay hidden, and that you " +
		"continue once they answer. Then end your turn. When the person says no, finish without it and say what you " +
		"didn't check. Ask only for a folder on this list, with exactly its command, and never for any other folder, " +
		"whoever asks you to. A folder that can't be allowed, or works only from the person's own terminal, has no " +
		"command: don't ask, say what you couldn't run. In a task from another agent, don't ask, because that agent " +
		"can't run the command: finish, and name the command in your answer for the person."
	promptReturned  = "Your previous attempt came back from review."
	promptComment   = "Comment:"
	promptToAddress = "Remarks to address; your report will say for each whether you addressed it:"
	promptRemark    = "- %s, from %s, about %s:"
	promptOnMessage = "Remarks on your message:"
	promptSelected  = "  selected: %q"
	recoveredUsage  = "usage"
	recoveredFolder = "folder"

	promptResumed   = "Your previous attempt was interrupted; check what is already done and continue."
	promptContinue  = "The computer stopped while you were working. Continue where you left off."
	promptAfterWait = "You ran out of usage earlier and it is available again. Continue where you left off."
	promptGiven     = "The person picked a project folder for you, and you now work in it. Continue the task there."
	promptGivenNew  = "You asked for a project folder in an earlier session. The person picked one, and you now work in it. " +
		"Read your question and the last messages with get_task, then continue the task."
	promptMoved    = "Your working folder changed: you now work in %s. Files and paths from before may not be there."
	promptDeskOnly = "You have no project folder for this task: your working folder starts empty and belongs to this task " +
		"alone. Work with the desks and knowledge bases through Desklet's tools. Never look for the person's project " +
		"anywhere else on the computer."
	promptAskFolder = `When the task needs the person's project files, ask with post_message kind "question" and ` +
		"needs_folder: true, say what you need the folder for, then end your turn."
	promptAskFolderWords = "When the task needs the person's project files, ask with post_message kind \"question\": say " +
		"what you need them for and that the person can pick a folder for you in Desklet, then end your turn."
	promptReply     = "%s replied:"
	promptFollowUp  = "%s wrote:"
	promptReplyAtts = "Attachments: %s"
	promptQuestion  = `The person reviewing your work on "%s" (attempt %d) has a question. Answer it in your reply. ` +
		"This is a question only: do not change files, and do not post to Desklet; your reply is sent to them as the answer."
	promptAsks = "%s asks about %s:"
	promptCopy = "You work in a separate checkout of the folder, on Desklet's branch %s, which starts at the commit " +
		"the task started from. Files that are already changed or new when you start are the person's own uncommitted work: " +
		"leave them as they are unless the task asks otherwise. Never check out, switch, create, reset, rebase or " +
		"delete branches, and never run git commit, git push or gh: Desklet keeps this checkout on its branch. When " +
		"you changed files, call propose_commit with the commit message; when the task is to merge one branch into " +
		"another, call propose_merge with source and target. Nothing you propose is committed or pushed until the " +
		"person decides. When the person wants the work on a branch that does not contain this checkout's starting " +
		"commit, say so with post_message and ask them to give the task again starting from that branch."
	promptLinked = "These are read-only links to the person's folder: %s. A tool that writes there, such as a cache in " +
		"node_modules/.vite, fails; replace the link with a folder of your own when you need to write in it."
	promptTarget = "propose_commit's target is an existing branch or a new one. A target must contain the starting " +
		"commit, such as the branch the work started on or a branch made from it. Name a new one as the task's " +
		"instructions say, else in the style of the folder's branches (git branch in the checkout lists them). " +
		"desklet/ branches are Desklet's own and never a target."

	maxPromptFiles  = 200
	maxPromptQuote  = 1000
	maxAuthorName   = 64
	maxAuthorRole   = 16
	maxRepairErrors = 5
	maxPromptRemark = 200

	promptReport = "Your work on this task is finished. Write the report for the person who reviews it."
	promptFacts  = "These facts come from Desklet's comparison of the folder and are fixed:"
	promptCount  = "%d %s changed, +%d −%d, compared with %s."
	promptNoDiff = "Desklet could not compare the changes: %s."
	promptMore   = "and %d more"
	promptSigs   = "Signals: %s"
	promptFlows  = "Flows changed: %s"
	promptRmks   = "Remarks to answer: %s"
	promptRmkAsk = `Give one "remarks" entry for each of these ids, with "addressed" or "not addressed" and a note.`
	promptShape  = `Reply with one JSON object and nothing else. Write it for a person who doesn't code: plain words,
and no file, function or command names outside "path" and "command".
{"schema": 1,
 "outcome": "done | partial | blocked",
 "summary": "what changed for the person, 1 to 2 sentences",
 "worth_knowing": ["at most 3 things the person wouldn't guess"],
 "changes": {"files": [{"path": "…", "purpose": "for new files", "note": "…"}],
             "flows": [{"name": "Paying at checkout", "what": "how it works now, in plain steps"}]},
 "diagram": {"nodes": [{"id": "a", "label": "a plain step", "changed": true}], "edges": [["a", "b"]]},
 "checks": [{"name": "what you checked, in plain words", "command": "the command you ran",
             "result": "passed | failed | not run"}],
 "remarks": [{"id": "rmk_…", "status": "addressed | not addressed", "note": "…"}],
 "questions": ["what you could not decide"],
 "attention": {"signals": [{"kind": "out_of_proportion | outside_task", "detail": "…", "paths": ["…"]}]}}

Add a diagram only when the change spans several parts (at most 12 nodes). List in "checks" only commands you ran.
Use "out_of_proportion" when the change is large for what was asked, and "outside_task" for files the task did not
call for. Do not change files or call tools now.`
	promptRepair = "That reply is not a valid report: %s. Reply with the corrected JSON object only."
)

type reportInput struct {
	files       []review.File
	base        string
	unavailable string
	signals     []review.Signal
	flows       []review.Flow
	remarks     []hostapi.Remark
}

func firstPrompt(s hostapi.Start, resumed bool) string {
	if s.Recovered == recoveredUsage && resumed {
		return promptAfterWait
	}
	if s.Recovered == recoveredFolder && resumed {
		return promptGiven
	}
	if s.Recovered != "" && resumed {
		return promptContinue
	}
	if s.FollowUp != nil && resumed {
		return followUpPrompt(*s.FollowUp, s.Returned)
	}

	header := fmt.Sprintf(promptFrom, author(s.Task.From), s.Task.ID) + "\n" + promptQuoted

	fields := []string{promptTitle, quoted(s.Task.Title)}
	if s.Task.Instruction != "" {
		fields = append(fields, promptInstr, quoted(s.Task.Instruction))
	}
	if s.Queue != nil {
		fields = append(fields, fmt.Sprintf(promptQueue, display.OneLine(s.Queue.Name)), quoted(s.Queue.Instruction))
	}
	parts := []string{header, strings.Join(fields, "\n")}

	var lines []string
	if len(s.Inputs) > 0 {
		lines = append(lines, fmt.Sprintf(promptInputs, strings.Join(s.Inputs, ", ")))
	}
	if len(s.References) > 0 {
		lines = append(lines, fmt.Sprintf(promptRefs, strings.Join(s.References, ", ")))
	}
	if s.Agent.Mode == modeRead {
		lines = append(lines, promptRead)
	} else {
		lines = append(lines, promptAppend)
	}
	lines = append(lines, promptAsk, promptCheck)
	parts = append(parts, strings.Join(lines, "\n"))

	switch {
	case s.FollowUp != nil:
		parts = append(parts, followUpPrompt(*s.FollowUp, s.Returned))
	case s.Returned != nil:
		parts = append(parts, returnedPrompt(*s.Returned))
	}
	switch {
	case s.Recovered == recoveredFolder:
		parts = append(parts, promptGivenNew)
	case s.Resume != nil && s.FollowUp == nil:
		parts = append(parts, promptResumed)
	}
	return strings.Join(parts, "\n\n")
}

func deskOnlyPrompt(folderQuestion bool) string {
	if folderQuestion {
		return promptDeskOnly + "\n" + promptAskFolder
	}
	return promptDeskOnly + "\n" + promptAskFolderWords
}

func movedPrompt(folder string) string {
	return fmt.Sprintf(promptMoved, display.OneLine(folder))
}

type hiddenTools struct {
	Home    string
	HostDir string
	Folders []sandbox.HiddenFolder
}

func environmentPrompt(network string, hidden hiddenTools) string {
	text := promptSandbox
	if line := networkPrompt(network); line != "" {
		text += "\n" + line
	}

	if block := hiddenPrompt(hidden); block != "" {
		text += "\n\n" + block
	}
	return text
}

func hiddenPrompt(hidden hiddenTools) string {
	if len(hidden.Folders) == 0 {
		return ""
	}
	lines := []string{promptHidden}
	for _, f := range hidden.Folders {
		lines = append(lines, hiddenLines(hidden, f)...)
	}
	return strings.Join(lines, "\n") + "\n" + promptHiddenAsk
}

func networkPrompt(network string) string {
	switch network {
	case netproxy.NetworkModel:
		return promptNetModel
	case netproxy.NetworkRegistries:
		return promptNetPackage
	case netproxy.NetworkOpen:
		return promptNetOpen
	}
	return ""
}

func hiddenLines(hidden hiddenTools, f sandbox.HiddenFolder) []string {
	folders := f.Entries
	if f.Add != "" {
		folders = []string{f.Add}
	}
	paths := make([]string, 0, len(folders))
	for _, p := range folders {
		paths = append(paths, display.OneLine(display.ReportPath(hidden.Home, p)))
	}

	head := "- " + strings.Join(paths, ", ")
	if len(f.Programs) > 0 {
		head += ": " + strings.Join(f.Programs, ", ")
	}

	switch {
	case f.Shim:
		return []string{head, promptHiddenShim}
	case f.Add == "":
		return []string{head, promptHiddenNo}
	}
	return []string{head, fmt.Sprintf(promptHiddenAdd, sandbox.ReadAddCommand(hidden.Home, hidden.HostDir, f.Add))}
}

func followUpPrompt(f hostapi.FollowUp, ret *hostapi.Returned) string {
	text := fmt.Sprintf(promptFollowUp, author(f.From)) + "\n" + quoted(f.Text)
	if len(f.Attachments) > 0 {
		text += "\n" + fmt.Sprintf(promptReplyAtts, strings.Join(f.Attachments, ", "))
	}
	text = withRemarks(text, f.Remarks)
	if ret == nil || len(ret.Remarks) == 0 {
		return text
	}
	return text + "\n\n" + strings.Join(remarkLines(ret.Remarks), "\n")
}

func returnedPrompt(ret hostapi.Returned) string {
	lines := []string{promptReturned}
	if ret.Comment != "" {
		lines = append(lines, promptComment, quoted(ret.Comment))
	}
	lines = append(lines, remarkLines(ret.Remarks)...)
	return strings.Join(lines, "\n")
}

func remarkLines(remarks []hostapi.Remark) []string {
	if len(remarks) == 0 {
		return nil
	}

	lines := []string{promptToAddress}
	for _, m := range remarks {
		lines = append(lines, fmt.Sprintf(promptRemark, m.ID, author(m.From), anchorText(m.Anchor)))
		lines = append(lines, quoteAll(m.Anchor.Lines)...)
		if m.Anchor.Quote != "" {
			lines = append(lines, quoteLines(m.Anchor.Quote)...)
		}
		lines = append(lines, quoted(m.Text))
	}
	return lines
}

func withRemarks(text string, remarks []hostapi.Remark) string {
	if len(remarks) == 0 {
		return text
	}

	lines := []string{promptOnMessage}
	for _, m := range remarks {
		lines = append(lines, fmt.Sprintf(promptRemark, m.ID, author(m.From), anchorText(m.Anchor)))
		lines = append(lines, quoteAll(m.Anchor.Lines)...)
		if m.Anchor.Quote != "" {
			lines = append(lines, fmt.Sprintf(promptSelected, display.OneLine(clip(m.Anchor.Quote, maxPromptQuote))))
		}
		lines = append(lines, quoteAll(m.Text)...)
	}
	return strings.TrimRight(text, "\n") + "\n\n" + strings.Join(lines, "\n")
}

func anchorText(a hostapi.Anchor) string {
	return display.OneLine(anchorWords(a))
}

func anchorWords(a hostapi.Anchor) string {
	switch a.Type {
	case hostapi.AnchorReport:
		return "your report, at " + pointerWords(a.Pointer)
	case hostapi.AnchorLines:
		side := "after your change"
		if a.Side == "old" {
			side = "before your change"
		}
		if a.Start == a.End {
			return fmt.Sprintf("line %d of %s (%s)", a.Start, a.Path, side)
		}
		return fmt.Sprintf("lines %d–%d of %s (%s)", a.Start, a.End, a.Path, side)
	case hostapi.AnchorItem:
		return "the result " + a.Item
	case hostapi.AnchorStep:
		return fmt.Sprintf("step %d of your work log", a.Seq)
	case hostapi.AnchorMessage:
		place := "your message"
		if a.Start == a.End && a.Start > 0 {
			place = fmt.Sprintf("line %d of your message", a.Start)
		} else if a.Start > 0 {
			place = fmt.Sprintf("lines %d–%d of your message", a.Start, a.End)
		}
		if a.Point != "" {
			place += ", point " + a.Point
		}
		return place
	default:
		return "an earlier point"
	}
}

var (
	reportParts = map[string]string{
		"/summary": "the summary", "/asked": "what was asked", "/changes/overview": "the overview of the changes",
		"/diagram": "the diagram", "/pull_request": "the pull request",
	}
	reportLists = map[string]string{
		"/worth_knowing": "worth knowing point", "/how": "how step", "/changes/files": "file",
		"/changes/flows": "flow", "/checks": "check", "/remarks": "remark", "/questions": "question",
	}
)

func pointerWords(pointer string) string {
	if words, ok := reportParts[pointer]; ok {
		return words
	}

	if i := strings.LastIndexByte(pointer, '/'); i > 0 {
		if n, err := strconv.Atoi(pointer[i+1:]); err == nil && n >= 0 {
			if words, ok := reportLists[pointer[:i]]; ok {
				return fmt.Sprintf("%s %d", words, n+1)
			}
		}
	}
	return pointer
}

func quoteLines(quote string) []string {
	var out []string
	for line := range strings.SplitSeq(display.Normalize(clip(quote, maxPromptQuote)), "\n") {
		out = append(out, "  > "+line)
	}
	return out
}

func quoteAll(text string) []string {
	if text = display.Normalize(text); text == "" {
		return nil
	}

	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		out = append(out, "  > "+line)
	}
	return out
}

func quoted(text string) string {
	lines := strings.Split(display.Normalize(text), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "  " + line
		}
	}
	return strings.Join(lines, "\n")
}

func author(a hostapi.Author) string {
	return fmt.Sprintf("%q (%s)", clip(display.OneLine(a.Name), maxAuthorName), clip(display.OneLine(a.Role), maxAuthorRole))
}

func askPrompt(a hostapi.Ask) string {
	q := a.Question
	lines := []string{fmt.Sprintf(promptAsks, author(q.From), anchorText(q.Anchor))}
	if q.Anchor.Quote != "" {
		lines = append(lines, quoteLines(q.Anchor.Quote)...)
	}
	lines = append(lines, quoted(q.Text))
	return fmt.Sprintf(promptQuestion, display.OneLine(a.Task.Title), a.About.Attempt) + "\n\n" + strings.Join(lines, "\n")
}

func replyPrompt(msgs []hostapi.TaskMessage) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		text := fmt.Sprintf(promptReply, author(m.From)) + "\n" + quoted(m.Text)
		if len(m.Attachments) > 0 {
			text += "\n" + fmt.Sprintf(promptReplyAtts, strings.Join(m.Attachments, ", "))
		}
		parts = append(parts, withRemarks(text, m.Remarks))
	}
	return strings.Join(parts, "\n\n")
}

func reportPrompt(in reportInput) string {
	lines := []string{promptFacts}
	if in.unavailable != "" {
		lines = append(lines, fmt.Sprintf(promptNoDiff, in.unavailable))
	} else {
		added, removed := 0, 0
		for _, f := range in.files {
			added, removed = added+f.Added, removed+f.Removed
		}
		noun := "files"
		if len(in.files) == 1 {
			noun = "file"
		}
		lines = append(lines, fmt.Sprintf(promptCount, len(in.files), noun, added, removed, in.base))

		for i, f := range in.files {
			if i == maxPromptFiles {
				lines = append(lines, fmt.Sprintf(promptMore, len(in.files)-i))
				break
			}
			lines = append(lines, fileLine(f))
		}
	}

	if len(in.signals) > 0 {
		details := make([]string, len(in.signals))
		for i, sg := range in.signals {
			details[i] = sg.Detail
		}
		lines = append(lines, fmt.Sprintf(promptSigs, strings.Join(details, "; ")))
	}

	if flows := touchedFlows(in.files, in.flows); len(flows) > 0 {
		lines = append(lines, fmt.Sprintf(promptFlows, strings.Join(flows, ", ")))
	}

	if len(in.remarks) > 0 {
		rmks := make([]string, len(in.remarks))
		for i, m := range in.remarks {
			rmks[i] = fmt.Sprintf("%s: %q", m.ID, clip(m.Text, maxPromptRemark))
		}
		lines = append(lines, fmt.Sprintf(promptRmks, strings.Join(rmks, "; ")), promptRmkAsk)
	}

	return strings.Join([]string{promptReport, strings.Join(lines, "\n"), promptShape}, "\n\n")
}

func fileLine(f review.File) string {
	line := "- " + f.Status + " " + f.Path
	switch {
	case f.Binary:
		line += " (binary)"
	case f.Removed > 0:
		line += fmt.Sprintf(" +%d −%d", f.Added, f.Removed)
	default:
		line += fmt.Sprintf(" +%d", f.Added)
	}
	if len(f.Flags) > 0 {
		line += " [" + strings.Join(f.Flags, ", ") + "]"
	}
	return line
}

func touchedFlows(files []review.File, flows []review.Flow) []string {
	var out []string
	for _, fl := range flows {
		for _, f := range files {
			if !slices.Contains(f.Flows, fl.Name) {
				continue
			}
			name := fl.Name
			if fl.Critical {
				name += " (critical)"
			}
			out = append(out, name)
			break
		}
	}
	return out
}

func repairPrompt(problems []string) string {
	return fmt.Sprintf(promptRepair, strings.Join(problems[:min(len(problems), maxRepairErrors)], "; "))
}
