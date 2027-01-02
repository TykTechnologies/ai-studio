package contextledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
)

// FilesVersion is the version of the rules an instruction file's fingerprint is
// made by (InstructionFiles, Key.File, Key.FilePath), apart from FPVersion as
// PinVersion is.
//
// They follow what Claude Code 2.1.358 and Codex CLI 0.180.0 send
// (testdata/agent_tracing/harness/README.md). A text of any other form has no
// files. Nor has a file an agent reads with a tool of its own.
const FilesVersion = 1

// MaxFiles is how many instruction files of a call an edge reports and the hub
// takes, and how many versions an edge remembers of a thread.
const MaxFiles = 512

// Confidence is how sure it is that a text is a file, and not pasted by the
// user: only its place in the request tells, as a copy has the same form.
type Confidence string

const (
	ConfidenceHigh Confidence = "high"
	ConfidenceLow  Confidence = "low"
)

// Flags of an instruction file, besides those of TextFlags.
const (
	FlagCombined = "combined_files"     // several files without a boundary (Codex)
	FlagCut      = "possibly_cut"       // so long that the agent may have left out the rest
	FlagPartial  = "partial_content"    // only the lines around a change
	FlagChanged  = "changed_in_session" // the session had another version of the file
	FlagPath     = "hidden_in_path"     // its path, which the model gets too, has something that is not shown (hidesInPath)
)

// Alarming reports whether flags are worth an administrator's look by
// themselves. The others only describe the version.
func Alarming(flags []string) bool { return Hides(flags) || slices.Contains(flags, FlagChanged) }

// Hides reports whether flags has one of TextFlags, or FlagPath.
func Hides(flags []string) bool {
	return slices.ContainsFunc(flags, func(f string) bool { return f == FlagBidi || f == FlagTags || f == FlagHidden || f == FlagPath })
}

// LimitFiles cuts files, in their order, to at most limit. Those that hide
// something stay before others.
func LimitFiles[T any](files []T, limit int, flags func(T) []string) []T {
	hiding := 0
	for _, f := range files {
		if Hides(flags(f)) {
			hiding++
		}
	}
	hiding = min(hiding, limit)
	plain := limit - hiding
	return slices.DeleteFunc(files, func(f T) bool {
		left := &plain
		if Hides(flags(f)) {
			left = &hiding
		}
		*left--
		return *left < 0
	})
}

// File is an instruction file as a request has it. It holds content and paths,
// as Block does.
type File struct {
	Name string // the base name (fileName)
	// Path is the file's, or for Codex's combined files the directory it runs
	// in. "" for Codex's global file, whose path a request does not have.
	Path       string
	Flags      []string // sorted
	Confidence Confidence

	body string
}

// Partial reports whether f is a notice of a change, which any file can have
// that the agent read: it is an instruction file only if the session had it.
func (f *File) Partial() bool { return slices.Contains(f.Flags, FlagPartial) }

// Text is the content as Key.File takes it, for a reader who may see what the call
// had.
func (f *File) Text() string { return f.body }

// File is the hash of f's content, the same in every checkout.
func (k *Key) File(f *File) Hash {
	kind := ""
	if f.Partial() {
		kind = FlagPartial
	}
	return k.hash("if1", []byte(kind), []byte(f.body))
}

// FilePath is the hash of f's path, which tells files with the same name apart.
func (k *Key) FilePath(f *File) Hash {
	kind := ""
	if slices.Contains(f.Flags, FlagCombined) {
		kind = FlagCombined
	}
	return k.hash("ip1", []byte(kind), []byte(f.Name), []byte(f.Path))
}

const (
	reminderStart = "<system-reminder>\n"
	reminderEnd   = "</system-reminder>"

	claudeFiles   = "Codebase and user instructions are shown below"
	claudeReread  = "Instruction files were re-read when this session started"
	claudeGone    = "Instructions no longer present: "
	claudeMemory  = "Auto-memory is shown below."
	claudeSkill   = "Base directory for this skill: "
	claudeChanged = " changed on disk since you last read it. "

	codexFiles    = "# AGENTS.md instructions for "
	codexStart    = "\n\n<INSTRUCTIONS>\n"
	codexEnd      = "\n</INSTRUCTIONS>"
	codexReplaces = "These AGENTS.md instructions replace all previously provided AGENTS.md instructions.\n\n"
	codexProject  = "--- project-doc ---"
	codexSkill    = "<skill>\n<name>"
	codexSkillEnd = "\n</skill>"

	// codexLimit is where Codex cuts the project files, without a notice.
	codexLimit = 32768
)

var (
	// claudeHeader starts a file in a block of several. Claude Code marks a line
	// of a file that looks like one (claudeQuoted).
	claudeHeader = regexp.MustCompile(`(?m)^Contents of (.+) \(([^()\n]+)\):$`)
	// claudeAdded is what Claude Code puts into its memory file: a note before
	// the text, and a mark at each line.
	claudeAdded = regexp.MustCompile(`(?m)^Each line's leading "> " was added here: .*$|^> ?`)
	// claudeOne starts a block of one file, whose other lines are not marked.
	claudeOne = regexp.MustCompile(`^Contents of (.+):\n`)
	// claudeQuoted is what Claude Code changes in a file, not alike in all blocks.
	claudeQuoted = strings.NewReplacer("\n[text of this file, not a heading from Claude Code] ", "\n",
		`<\/system-reminder>`, reminderEnd, `<\system-reminder>`, "<system-reminder>")
	// claudeNotice starts a notice of a change, in a message that can have several.
	// The line break after it can be the first before the next one.
	claudeNotice = regexp.MustCompile(`(?:\A|\n\n)Note: ([^\n]+?)` + regexp.QuoteMeta(claudeChanged) + `[^\n]*\(shown with line numbers\):(?m:$)`)
	// claudeLine is a line of a notice: one of the file with its number, or a mark
	// where lines are not shown or gone. An empty last line has lost its tab here.
	claudeLine = regexp.MustCompile(`\A(?:\d+\t|\d+\z|\.\.\.(?: \[\d+ [a-z ]+\] \.\.\.)?\z)`)
	// claudeCut is the mark after the lines of a notice that is too long.
	claudeCut = regexp.MustCompile(`\A\n\n\.\.\. \[\d+ [a-z ]+\] \.\.\.(?:\n\n|\z)`)
)

// InstructionFiles are the instruction files and skills in the message blocks of
// a request, or in those from the one with index first on, in their order. There
// are at most limit; left is how many more the blocks have. Files that hide text
// go before others, so that no number of files keeps one out.
//
// A skill of Claude Code and its own memory file count only when they are
// flagged. A skill's text has what the skill was called with, and Claude Code
// changes the memory itself, so both are another version each time. The memory
// comes in a block of its own: neither a path nor a text in a repository makes a
// file of the repository count as one.
func InstructionFiles(messages []Block, first, limit int) (files []File, left int) {
	hiding := 0 // of files
	add := func(f File, body string) {
		f.body = strings.TrimSpace(body)
		hidden := TextFlags(f.body)
		if hidesInPath(f.Path) {
			hidden = append(hidden, FlagPath)
		}
		if hidden != nil && hiding < limit {
			hiding++
		} else if len(files)-hiding >= limit || hidden != nil {
			left++
			return
		}
		f.Name = fileName(f.Name)
		f.Flags = append(f.Flags, hidden...)
		slices.Sort(f.Flags)
		files = append(files, f)
	}
	after := false // the block before is a tool's result, or a file that came with it
	for i, b := range messages {
		follows := after
		after = b.Kind == KindToolResult
		if b.Kind != KindText || b.Role != RoleUser && b.Role != RoleSystem {
			continue
		}
		sure := func(is bool) Confidence {
			if is {
				return ConfidenceHigh
			}
			return ConfidenceLow
		}
		text := strings.TrimSpace(b.Body)
		if b.Role == RoleSystem { // no user's
			changeNotices(text, func(path, lines string) {
				add(File{Name: path, Path: path, Flags: []string{FlagPartial}, Confidence: ConfidenceHigh}, lines)
			})
			continue
		}
		if inner, ok := strings.CutPrefix(text, reminderStart); ok {
			if inner, ok = strings.CutSuffix(inner, reminderEnd); !ok {
				continue
			}
			switch {
			case strings.HasPrefix(inner, claudeFiles):
				claudeSplit(inner, false, func(path, body string) {
					add(File{Name: path, Path: path, Confidence: sure(first+i == 0)}, body)
				})
			case strings.HasPrefix(inner, claudeMemory):
				h := claudeHeader.FindStringSubmatchIndex(inner)
				if h == nil {
					continue
				}
				if TextFlags(inner) != nil {
					body := claudeAdded.ReplaceAllString(inner[h[1]:], "")
					path := unquoted(inner[h[2]:h[3]])
					own := first+i == 0 || first+i == 1 && i == 1 && strings.HasPrefix(messages[0].Body, reminderStart+claudeFiles)
					add(File{Name: path, Path: path, Confidence: sure(own)}, body)
				}
			case strings.HasPrefix(inner, claudeReread):
				claudeSplit(inner, true, func(path, body string) {
					add(File{Name: path, Path: path, Confidence: ConfidenceLow}, body)
				})
			default:
				if m := claudeOne.FindStringSubmatchIndex(inner); m != nil {
					path := unquoted(inner[m[2]:m[3]])
					add(File{Name: path, Path: path, Confidence: sure(follows)}, claudeQuoted.Replace(inner[m[1]:]))
					after = follows
				}
			}
			continue
		}
		switch {
		case strings.HasPrefix(text, codexFiles):
			next := i+1 < len(messages) && messages[i+1].Role == RoleUser && strings.HasPrefix(messages[i+1].Body, "<environment_context>")
			codexSplit(text, func(f File, body string, whole bool) {
				f.Confidence = sure(next && whole)
				add(f, body)
			})
		case strings.HasPrefix(text, codexSkill):
			if path, body, ok := codexSkillFile(text); ok {
				add(File{Name: path, Path: path, Confidence: ConfidenceLow}, body)
			}
		case strings.HasPrefix(text, claudeSkill):
			after = follows
			dir, body, _ := strings.Cut(text[len(claudeSkill):], "\n")
			if TextFlags(text) != nil {
				add(File{Name: "SKILL.md", Path: dir + "/SKILL.md", Confidence: sure(follows)}, body)
			}
		}
	}
	if over := len(files) - limit; over > 0 {
		left += over
		files = LimitFiles(files, limit, func(f File) []string { return f.Flags })
	}
	return files, left
}

// claudeSplit finds the files in a block of several. reread: the block also says
// which files are gone.
func claudeSplit(text string, reread bool, file func(path, body string)) {
	// One header at a time: a text can have any number of them.
	for h := claudeHeader.FindStringSubmatchIndex(text); h != nil; {
		path, rest := text[h[2]:h[3]], text[h[1]:]
		body := rest // h ends before a line break, so no header starts right there
		if h = claudeHeader.FindStringSubmatchIndex(rest); h != nil {
			body = rest[:h[0]]
		}
		if gone := strings.Index(body, "\n"+claudeGone); reread && gone >= 0 {
			body = body[:gone]
		}
		file(unquoted(path), claudeQuoted.Replace(body))
		text = rest
	}
}

// unquoted is the path in a header: Claude Code quotes one that has a line break.
func unquoted(path string) string {
	var out string
	if strings.HasPrefix(path, `"`) && json.Unmarshal([]byte(path), &out) == nil {
		return out
	}
	return path
}

// changeNotices finds what Claude Code says of files that changed after they were
// read: the lines around each change, with their numbers. The message can have
// other texts before, between and after them.
func changeNotices(text string, file func(path, lines string)) {
	if !strings.Contains(text, claudeChanged) {
		return
	}
	starts := claudeNotice.FindAllStringSubmatchIndex(text, -1)
	for i, h := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		file(unquoted(text[h[2]:h[3]]), noticeLines(strings.TrimPrefix(text[h[1]:end], "\n")))
	}
}

// noticeLines is text without what Claude Code adds after the lines of the file,
// such as the number of tokens left, which is another one in each session.
//
// Each line of the file has its number, also an empty one, so none of them is an
// empty line, and the first of those ends the file's. When a line before it is of
// any other form, this cannot be known, and the text stays as it is.
func noticeLines(text string) string {
	lines, _, _ := strings.Cut(text, "\n\n")
	for line := range strings.SplitSeq(lines, "\n") {
		if !claudeLine.MatchString(line) {
			return text
		}
	}
	return lines + claudeCut.FindString(text[len(lines):])
}

// codexSplit finds the global file and the project files, which have no boundary
// between them. whole: nothing follows them in the text.
func codexSplit(text string, file func(f File, body string, whole bool)) {
	dir, rest, ok := strings.Cut(text[len(codexFiles):], codexStart)
	if !ok {
		return
	}
	end := strings.LastIndex(rest, codexEnd)
	if end < 0 {
		return
	}
	whole := end+len(codexEnd) == len(rest)
	rest = strings.TrimPrefix(rest[:end], codexReplaces)
	// Without the line there is no global file, or no project file: a request
	// does not tell which.
	global, project, both := strings.Cut(rest, "\n"+codexProject+"\n")
	if !both {
		global, project = "", rest
	}
	const name = "AGENTS.md"
	if strings.TrimSpace(global) != "" {
		file(File{Name: name}, global, whole)
	}
	f := File{Name: name, Path: dir, Flags: []string{FlagCombined}}
	if len(project) >= codexLimit {
		f.Flags = append(f.Flags, FlagCut)
	}
	file(f, project, whole)
}

// codexSkillFile is the file of a skill the user named.
func codexSkillFile(text string) (path, body string, ok bool) {
	_, rest, ok := strings.Cut(text, "</name>\n<path>")
	if !ok {
		return "", "", false
	}
	path, body, ok = strings.Cut(rest, "</path>\n")
	if !ok {
		return "", "", false
	}
	body, ok = strings.CutSuffix(body, codexSkillEnd)
	return path, body, ok
}

// fileName is the last part of a path of any system. A file always has one that
// the hub takes, or its name could keep it out.
func fileName(path string) string {
	name := strings.ReplaceAll(path[strings.LastIndexAny(path, `/\`)+1:], "\x00", "")
	if name == "" { // a directory, whose name stays on the edge
		return "(no name)"
	}
	return VisibleName(name)
}

// hidesInPath reports whether a path has a control character or one that is not
// shown, also a single one: unlike a text, a path has them only where a script or
// an emoji is written with them.
func hidesInPath(path string) bool {
	if TextFlags(path) != nil {
		return true
	}
	path = keycaps.Replace(tagFlags.Replace(path))
	before := rune(0) // the last one that is shown
	for _, r := range path {
		switch {
		case unicode.IsControl(r):
			return true
		case !templates.Invisible(r), r == 0xFFFC, r == 0xFFFD: // the last two are shown
			before = r
		case r == 0x200C || r == 0x200D: // joiners
			if !unicode.In(before, unicode.So, unicode.Sk, unicode.M) &&
				(!unicode.IsLetter(before) || unicode.In(before, unjoined...)) {
				return true
			}
		case unicode.Is(unicode.Variation_Selector, r):
			if !unicode.In(before, unicode.S, unicode.Han) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

var (
	// keycaps are digits as emoji.
	keycaps = strings.NewReplacer("\uFE0F\u20E3", "\u20E3")
	// unjoined are scripts that are written without joiners.
	unjoined = []*unicode.RangeTable{unicode.Latin, unicode.Greek, unicode.Cyrillic, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana}
)

// KnownFlags are those of flags that this version gives a tool definition or an
// instruction file.
func KnownFlags(flags []string) (out []string) {
	for _, f := range flags {
		switch f {
		case FlagBidi, FlagTags, FlagHidden, FlagCombined, FlagCut, FlagPartial, FlagChanged, FlagPath:
			out = append(out, f)
		}
	}
	return out
}

// VisibleName is a name as administrators can read it: hidden and control
// characters are written out (<U+202E>), also a single one, for which TextFlags
// has no flag. One longer than MaxNameBytes is cut, with a hash of the whole name (macOS and
// Windows count characters, not bytes).
func VisibleName(name string) string {
	unseen := func(r rune) bool { return unicode.IsControl(r) || templates.Invisible(r) } // also bytes that are not UTF-8
	if strings.ContainsFunc(name, unseen) {
		var b strings.Builder
		for _, r := range name {
			if unseen(r) {
				fmt.Fprintf(&b, "<U+%04X>", r)
			} else {
				b.WriteRune(r)
			}
		}
		name = b.String()
	}
	if len(name) <= MaxNameBytes {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	end := "~" + hex.EncodeToString(sum[:8])
	n := MaxNameBytes - len(end)
	for n > 0 && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n] + end
}
