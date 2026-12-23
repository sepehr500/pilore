// Package session streams pi JSONL session files into a compact, derived
// representation. It is the only place that knows the on-disk format.
//
// A session file is one JSON object per line. Entry types observed in the
// wild: session, session_info, message, model_change, thinking_level_change,
// compaction, branch_summary, custom_message, custom. Message content is
// either a plain string or an array of typed parts (text, thinking, toolCall,
// image). Tool-result lines can be multiple megabytes, so we never load a
// whole file into memory and never use bufio.Scanner's default buffer.
package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Text caps keep the FTS index lean. Tool output dominates the raw bytes and
// is mostly noise for recall; the preview reads the real file anyway.
const (
	ChatTextCap = 8_000
	ToolTextCap = 600
)

// Role labels stored in the index; also used by the UI.
const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolResult = "toolResult"
	RoleName       = "name"
	RoleCompaction = "compaction"
	RoleCustom     = "custom"
)

// Turn is one indexed unit of text, addressable by its 1-based JSONL line.
type Turn struct {
	Line int
	Role string
	Text string
	TS   time.Time

	// Sub-parts populated for RoleAssistant so the session-level index can
	// weight prose separately from toolCall arguments and thinking blocks.
	Prose    string
	ToolText string
	Thinking string
}

// FileRef is a file touched by a read/edit/write tool call.
type FileRef struct {
	Path string
	Kind string // read | edit | write
	N    int
}

// Command is a bash tool invocation, normalised to its first token(s).
type Command struct {
	Cmd string
	N   int
}

// Session is everything pilore derives from one JSONL file.
type Session struct {
	File          string
	ID            string
	Name          string
	PastNames     []string // earlier titles before the final Name, deduplicated
	CWD           string
	ParentSession string

	Created  time.Time
	Modified time.Time // max timestamp seen in the file

	UserTurns   int
	Messages    int
	Compactions int
	Cost        float64
	Models      []string // distinct, in order of first appearance

	FirstMessage string // first user message, collapsed
	LastMessage  string // last user message, collapsed

	// UserTS is the sorted timestamp (ms) of every user message. It drives
	// visits, span, sparklines and importance, all computed at render time.
	UserTS []int64

	Turns    []Turn
	Files    []FileRef
	Commands []Command
}

// ---------------------------------------------------------------------------
// Wire format (only the fields we read)
// ---------------------------------------------------------------------------

type entry struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	Timestamp     string          `json:"timestamp"`
	CWD           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
	Name          string          `json:"name"`
	Title         string          `json:"title"` // omp: header, "title" slot, "title_change"
	Summary       string          `json:"summary"`
	Content       json.RawMessage `json:"content"`
	Message       *message        `json:"message"`
}

type message struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	Timestamp int64           `json:"timestamp"`
	Model     string          `json:"model"`
	ToolName  string          `json:"toolName"`
	Usage     *struct {
		Cost *struct {
			Total float64 `json:"total"`
		} `json:"cost"`
	} `json:"usage"`
}

type part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ---------------------------------------------------------------------------
// Parsing
// ---------------------------------------------------------------------------

// ParseFile streams one session file. Malformed lines are skipped; a file
// with no session header still parses (ID/CWD stay empty).
func ParseFile(path string) (*Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s, err := Parse(f)
	if err != nil {
		return nil, err
	}
	s.File = path
	return s, nil
}

// Parse reads JSONL from r. Exported for tests and for backup verification.
func Parse(r io.Reader) (*Session, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	s := &Session{}
	files := map[string]*FileRef{}
	cmds := map[string]int{}
	models := map[string]bool{}
	var nameState nameTracker
	var lastTS time.Time
	line := 0

	for {
		raw, err := br.ReadBytes('\n')
		if len(raw) == 0 && err != nil {
			break
		}
		line++
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 {
			var e entry
			if json.Unmarshal(raw, &e) == nil {
				if ts, ok := parseTS(e.Timestamp); ok && ts.After(lastTS) {
					lastTS = ts
				}
				s.consume(line, &e, files, cmds, models, &nameState)
			}
		}
		if err != nil {
			break // io.EOF or a read error after the last line
		}
	}

	if s.Name != "" {
		s.Turns = append(s.Turns, Turn{Line: nameState.line, Role: RoleName, Text: truncate(s.Name, ChatTextCap)})
		for _, prev := range nameState.history {
			if prev != s.Name {
				s.PastNames = append(s.PastNames, prev)
			}
		}
	}

	s.Modified = lastTS
	if s.Modified.IsZero() {
		s.Modified = s.Created
	}
	sort.Slice(s.UserTS, func(i, j int) bool { return s.UserTS[i] < s.UserTS[j] })
	s.Files = flattenFiles(files)
	s.Commands = flattenCommands(cmds)
	return s, nil
}

type nameTracker struct {
	line    int
	seen    map[string]bool
	history []string
}

func (s *Session) consume(line int, e *entry, files map[string]*FileRef, cmds map[string]int, models map[string]bool, names *nameTracker) {
	switch e.Type {
	case "session":
		s.ID, s.CWD, s.ParentSession = e.ID, e.CWD, e.ParentSession
		if ts, ok := parseTS(e.Timestamp); ok {
			s.Created = ts
		}
		if e.Title != "" && s.Name == "" { // omp puts the initial title on the header
			s.setName(line, e.Title, names)
		}
	case "session_info": // pi
		s.setName(line, e.Name, names)
	case "title", "title_change": // oh-my-pi: fixed-width first-line slot, and per-rename entries
		s.setName(line, e.Title, names)
	case "compaction", "branch_summary":
		if e.Type == "compaction" {
			s.Compactions++
		}
		if e.Summary != "" {
			s.Turns = append(s.Turns, Turn{Line: line, Role: RoleCompaction, Text: truncate(Collapse(e.Summary), ChatTextCap), TS: tsOf(e.Timestamp)})
		}
	case "custom_message":
		if text := Collapse(ContentText(e.Content, false)); text != "" {
			s.Turns = append(s.Turns, Turn{Line: line, Role: RoleCustom, Text: truncate(text, ChatTextCap), TS: tsOf(e.Timestamp)})
		}
	case "message":
		s.consumeMessage(line, e, files, cmds, models)
	}
}

// setName records a (re)name; the last one wins as s.Name and earlier titles
// are preserved in PastNames so auto-renames don't spam RoleName turns.
func (s *Session) setName(line int, name string, names *nameTracker) {
	name = Collapse(name)
	if name == "" || name == s.Name {
		return
	}
	if s.Name != "" {
		if names.seen == nil {
			names.seen = map[string]bool{}
		}
		if !names.seen[s.Name] {
			names.seen[s.Name] = true
			names.history = append(names.history, s.Name)
		}
	}
	s.Name = name
	names.line = line
}

func (s *Session) consumeMessage(line int, e *entry, files map[string]*FileRef, cmds map[string]int, models map[string]bool) {
	m := e.Message
	if m == nil || m.Role == "" {
		return
	}
	s.Messages++
	ts := tsOf(e.Timestamp)
	if m.Timestamp > 0 {
		ts = time.UnixMilli(m.Timestamp)
	}

	switch m.Role {
	case RoleUser:
		s.UserTurns++
		if !ts.IsZero() {
			s.UserTS = append(s.UserTS, ts.UnixMilli())
		}
		text := Collapse(ContentText(m.Content, false))
		if text != "" {
			if s.FirstMessage == "" {
				s.FirstMessage = text
			}
			s.LastMessage = text
			s.Turns = append(s.Turns, Turn{Line: line, Role: RoleUser, Text: truncate(text, ChatTextCap), TS: ts})
		}
	case RoleAssistant:
		if m.Model != "" && !models[m.Model] {
			models[m.Model] = true
			s.Models = append(s.Models, m.Model)
		}
		if m.Usage != nil && m.Usage.Cost != nil {
			s.Cost += m.Usage.Cost.Total
		}
		extractToolCalls(m.Content, files, cmds)
		prose, tc, thinking := ExtractAssistantParts(m.Content)
		prose = Collapse(prose)
		tc = Collapse(tc)
		thinking = Collapse(thinking)
		text := joinBudgeted(ChatTextCap, prose, tc, thinking)
		if text != "" {
			s.Turns = append(s.Turns, Turn{
				Line:     line,
				Role:     RoleAssistant,
				Text:     text,
				TS:       ts,
				Prose:    truncate(prose, ChatTextCap),
				ToolText: truncate(tc, ToolTextCap*2),
				Thinking: truncate(thinking, ChatTextCap/2),
			})
		}
	case RoleToolResult:
		text := Collapse(ContentText(m.Content, false))
		if text != "" {
			s.Turns = append(s.Turns, Turn{Line: line, Role: RoleToolResult, Text: truncate(text, ToolTextCap), TS: ts})
		}
	}
}

// ---------------------------------------------------------------------------
// Content helpers
// ---------------------------------------------------------------------------

// ContentText flattens message content (string or part array) to text.
// With details=true, thinking and toolCall parts are included after prose so
// long thinking blocks never truncate the actual reply.
func ContentText(raw json.RawMessage, details bool) string {
	prose, tc, thinking := ExtractAssistantParts(raw)
	if !details {
		return prose
	}
	var out []string
	for _, s := range []string{prose, tc, thinking} {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n\n")
}

// ExtractAssistantParts splits message content into prose (text + image),
// toolCall invocations, and thinking blocks.
func ExtractAssistantParts(raw json.RawMessage) (prose, toolCalls, thinking string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", "", ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return stripControl(s), "", ""
		}
		return "", "", ""
	}
	if raw[0] != '[' {
		return "", "", ""
	}
	var parts []part
	if json.Unmarshal(raw, &parts) != nil {
		return "", "", ""
	}
	var pb, tb, hb strings.Builder
	appendPart := func(b *strings.Builder, s string) {
		if s == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(s)
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
			appendPart(&pb, p.Text)
		case "image":
			appendPart(&pb, "[image]")
		case "toolCall":
			appendPart(&tb, "toolCall "+p.Name+" "+string(p.Arguments))
		case "thinking":
			appendPart(&hb, p.Thinking)
		}
	}
	return stripControl(pb.String()), stripControl(tb.String()), stripControl(hb.String())
}

// joinBudgeted joins non-empty priority-ordered sections within cap bytes,
// guaranteeing earlier sections (prose) are never crowded out by later ones
// (thinking).
func joinBudgeted(capBytes int, parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		rem := capBytes - b.Len()
		if rem <= 0 {
			break
		}
		if b.Len() > 0 {
			if rem <= 1 {
				break
			}
			b.WriteByte(' ')
			rem--
		}
		b.WriteString(truncate(p, rem))
	}
	return b.String()
}

var fileTools = map[string]string{"read": "read", "edit": "edit", "write": "write"}

func extractToolCalls(raw json.RawMessage, files map[string]*FileRef, cmds map[string]int) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return
	}
	var parts []part
	if json.Unmarshal(raw, &parts) != nil {
		return
	}
	for _, p := range parts {
		if p.Type != "toolCall" {
			continue
		}
		if kind, ok := fileTools[p.Name]; ok {
			var a struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(p.Arguments, &a) == nil && a.Path != "" {
				key := kind + "\x00" + a.Path
				if ref, ok := files[key]; ok {
					ref.N++
				} else {
					files[key] = &FileRef{Path: a.Path, Kind: kind, N: 1}
				}
			}
		} else if p.Name == "bash" {
			var a struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(p.Arguments, &a) == nil {
				if c := NormalizeCommand(a.Command); c != "" {
					cmds[c]++
				}
			}
		}
	}
}

// NormalizeCommand reduces a shell command to a short, groupable signature:
// the first pipeline stage, leading env assignments and `cd …&&` prefixes
// dropped, at most three tokens, flags kept, arguments after the third
// token elided. `cd x && go test ./... -v` → `go test ./...`.
func NormalizeCommand(cmd string) string {
	cmd = strings.TrimSpace(strings.SplitN(cmd, "\n", 2)[0])
	// Drop leading `cd … &&` / `cd … ;` segments.
	for {
		trimmed := strings.TrimSpace(cmd)
		if !strings.HasPrefix(trimmed, "cd ") {
			break
		}
		idx := strings.IndexAny(trimmed, "&;")
		if idx < 0 {
			return ""
		}
		cmd = strings.TrimLeft(trimmed[idx:], "&; ")
	}
	// First pipeline / logical stage only; drop heredocs and redirects.
	if i := strings.IndexAny(cmd, "|&;<>"); i >= 0 {
		cmd = cmd[:i]
	}
	fields := strings.Fields(cmd)
	// Skip env assignments.
	for len(fields) > 0 && envAssign.MatchString(fields[0]) {
		fields = fields[1:]
	}
	if len(fields) == 0 || !commandStart.MatchString(fields[0]) {
		return ""
	}
	if len(fields) > 3 {
		fields = fields[:3]
	}
	return strings.Join(fields, " ")
}

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// A command starts with a word, a path, or ~ — never a flag or a quote.
var commandStart = regexp.MustCompile(`^[A-Za-z0-9_./~]`)

func flattenFiles(m map[string]*FileRef) []FileRef {
	out := make([]FileRef, 0, len(m))
	for _, r := range m {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func flattenCommands(m map[string]int) []Command {
	out := make([]Command, 0, len(m))
	for c, n := range m {
		out = append(out, Command{Cmd: c, N: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Cmd < out[j].Cmd
	})
	return out
}

// ---------------------------------------------------------------------------
// Small utilities
// ---------------------------------------------------------------------------

var wsRun = regexp.MustCompile(`\s+`)

// Collapse squeezes whitespace runs to a single space and trims.
func Collapse(s string) string {
	return strings.TrimSpace(wsRun.ReplaceAllString(s, " "))
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\-_]`)

// stripControl removes ANSI escapes and non-printable control bytes. Session
// text is untrusted terminal input.
func stripControl(s string) string {
	s = ansi.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f && !(r >= 0x80 && r <= 0x9f) {
			return r
		}
		return -1
	}, s)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

func parseTS(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func tsOf(s string) time.Time {
	t, _ := parseTS(s)
	return t
}

// ProjectName is the short label shown for a cwd: its base name, or the
// last two segments when the base is generic (src, app, …).
func ProjectName(cwd string) string {
	if cwd == "" {
		return "~"
	}
	base := filepath.Base(cwd)
	switch base {
	case "src", "app", "packages", "apps", "web", "api", "client", "server":
		return filepath.Base(filepath.Dir(cwd)) + "/" + base
	}
	return base
}
