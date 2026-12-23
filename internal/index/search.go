package index

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sepehr500/pilore/internal/session"
)

// ---------------------------------------------------------------------------
// Session-level document builder + identifier expansion
// ---------------------------------------------------------------------------

// Per-column byte caps for session_docs keep the session-level FTS index fast
// and bounded even on multi-thousand-turn sessions.
const (
	docTitleCap     = 4_000
	docProjectCap   = 1_000
	docUserCap      = 128_000
	docSummaryCap   = 32_000
	docFilesCmdsCap = 32_000
	docAsstCap      = 128_000
	docToolCap      = 64_000
)

type sessionDoc struct {
	title         string
	project       string
	userText      string
	summary       string
	filesCmds     string
	assistantText string
	toolText      string
}

func buildSessionDoc(s *session.Session) sessionDoc {
	// Title column mirrors Meta.Title(): current Name when set, else FirstMessage.
	// Keeping named sessions' title clean prevents long handoff prompts in
	// FirstMessage from triggering false TitleHit boosts.
	titleRaw := s.Name
	if titleRaw == "" {
		titleRaw = s.FirstMessage
	}

	projRaw := joinNonEmpty(" ", session.ProjectName(s.CWD), s.CWD)

	var userB, sumB, asstB, toolB strings.Builder
	appendCap := func(b *strings.Builder, text string, capBytes int) {
		if text == "" || b.Len() >= capBytes {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		rem := capBytes - b.Len()
		if len(text) > rem {
			text = cutUTF8(text, rem)
		}
		b.WriteString(text)
	}

	// Historical titles go into summary (searchable, without TitleHit inflation).
	for _, old := range s.PastNames {
		appendCap(&sumB, old, docSummaryCap)
	}

	for _, t := range s.Turns {
		switch t.Role {
		case session.RoleUser:
			appendCap(&userB, t.Text, docUserCap)
		case session.RoleCompaction, session.RoleCustom:
			appendCap(&sumB, t.Text, docSummaryCap)
		case session.RoleAssistant:
			if t.Prose != "" {
				appendCap(&asstB, t.Prose, docAsstCap)
			} else if t.ToolText == "" && t.Thinking == "" {
				appendCap(&asstB, t.Text, docAsstCap)
			}
			if t.ToolText != "" {
				appendCap(&toolB, t.ToolText, docToolCap)
			}
			if t.Thinking != "" {
				appendCap(&toolB, t.Thinking, docToolCap)
			}
		case session.RoleToolResult:
			appendCap(&toolB, t.Text, docToolCap)
		}
	}

	var fcB strings.Builder
	for _, f := range s.Files {
		appendCap(&fcB, f.Path, docFilesCmdsCap)
	}
	for _, c := range s.Commands {
		appendCap(&fcB, c.Cmd, docFilesCmdsCap)
	}

	return sessionDoc{
		title:         expandIdentifiers(cutUTF8(titleRaw, docTitleCap), docTitleCap),
		project:       expandIdentifiers(cutUTF8(projRaw, docProjectCap), docProjectCap),
		userText:      expandIdentifiers(userB.String(), docUserCap),
		summary:       expandIdentifiers(sumB.String(), docSummaryCap),
		filesCmds:     expandIdentifiers(fcB.String(), docFilesCmdsCap),
		assistantText: expandIdentifiers(asstB.String(), docAsstCap),
		toolText:      expandIdentifiers(toolB.String(), docToolCap),
	}
}

// expandIdentifiers appends deduplicated camelCase / snake_case sub-tokens to
// the end of s so searching "header" matches "AutoHeader" and "turns" matches
// "user_turns" without altering original phrase adjacency inside s.
func expandIdentifiers(s string, capBytes int) string {
	if s == "" {
		return ""
	}
	seen := map[string]bool{}
	var extras []string
	var start = -1
	flush := func(word string) {
		parts := splitIdentifier(word)
		if len(parts) <= 1 {
			return
		}
		for _, p := range parts {
			if len(p) < 2 || seen[p] {
				continue
			}
			seen[p] = true
			extras = append(extras, p)
		}
	}
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			flush(s[start:i])
			start = -1
		}
	}
	if start >= 0 {
		flush(s[start:])
	}
	if len(extras) == 0 {
		return s
	}
	suffix := "\n" + strings.Join(extras, " ")
	if len(s)+len(suffix) > capBytes+4096 {
		suffix = cutUTF8(suffix, max(0, capBytes+4096-len(s)))
	}
	return s + suffix
}

// splitIdentifier splits snake_case and camelCase / PascalCase words into
// lowercase parts ("AutoHeader" -> ["auto", "header"], "pylon_tickets" -> ["pylon", "tickets"]).
func splitIdentifier(w string) []string {
	var parts []string
	for _, seg := range strings.Split(w, "_") {
		if seg == "" {
			continue
		}
		rs := []rune(seg)
		start := 0
		for i := 1; i < len(rs); i++ {
			prev, cur := rs[i-1], rs[i]
			split := false
			// lower/digit -> Upper: "autoHeader" / "v2Api"
			if (unicode.IsLower(prev) || unicode.IsDigit(prev)) && unicode.IsUpper(cur) {
				split = true
			}
			// Acronym followed by Capitalized word: "HTTPServer" -> "HTTP", "Server"
			if unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(rs) && unicode.IsLower(rs[i+1]) {
				split = true
			}
			if split {
				parts = append(parts, strings.ToLower(string(rs[start:i])))
				start = i
			}
		}
		parts = append(parts, strings.ToLower(string(rs[start:])))
	}
	return parts
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// ---------------------------------------------------------------------------
// Query parsing (free text + phrases + exclusions + inline filters)
// ---------------------------------------------------------------------------

// ParsedQuery is a structured representation of a user search query.
type ParsedQuery struct {
	Raw     string
	Terms   []string // positive unquoted terms
	Phrases []string // positive explicit "quoted phrases"
	Exclude []string // -term or -"phrase"
	Project string   // p:/proj:/project: substring filter on cwd
	File    string   // f:/file: substring filter on touched files
	Scope   string   // in:/role: title | user | chat | assistant | tool
	After   time.Time
	Before  time.Time
}

// Empty reports whether the query has neither search terms nor active filters.
func (q ParsedQuery) Empty() bool {
	return len(q.Terms) == 0 && len(q.Phrases) == 0 && len(q.Exclude) == 0 &&
		q.Project == "" && q.File == "" && q.Scope == "" && q.After.IsZero() && q.Before.IsZero()
}

// HasText reports whether the query has positive full-text terms or phrases.
func (q ParsedQuery) HasText() bool {
	return len(q.Terms) > 0 || len(q.Phrases) > 0
}

// HighlightTerms returns the plain words to highlight in titles and excerpts
// (excluding filter directives like p:starkblast and negated terms).
func (q ParsedQuery) HighlightTerms() []string {
	var out []string
	for _, t := range q.Terms {
		out = append(out, t)
	}
	for _, p := range q.Phrases {
		out = append(out, strings.Fields(p)...)
	}
	return out
}

// ParseQuery parses free-text words, "quoted phrases", -exclusions, and
// inline filters: p:/project:, f:/file:, in:/role:, after:/since:, before:.
func ParseQuery(raw string) ParsedQuery {
	return parseQueryAt(raw, time.Now())
}

func parseQueryAt(raw string, now time.Time) ParsedQuery {
	q := ParsedQuery{Raw: raw}
	tokens := lexQuery(raw)
	for _, tok := range tokens {
		if tok.quoted {
			if tok.neg {
				if tok.val != "" {
					q.Exclude = append(q.Exclude, tok.val)
				}
			} else if tok.val != "" {
				q.Phrases = append(q.Phrases, tok.val)
			}
			continue
		}
		if tok.neg {
			if tok.val != "" {
				q.Exclude = append(q.Exclude, tok.val)
			}
			continue
		}
		if k, v, ok := strings.Cut(tok.val, ":"); ok && v != "" {
			switch strings.ToLower(k) {
			case "p", "proj", "project":
				q.Project = v
				continue
			case "f", "file":
				q.File = v
				continue
			case "in", "role":
				if sc := normalizeScope(v); sc != "" {
					q.Scope = sc
					continue
				}
			case "after", "since":
				if t, ok := parseDateSpec(v, now); ok {
					q.After = t
					continue
				}
			case "before", "until":
				if t, ok := parseDateSpec(v, now); ok {
					q.Before = t
					continue
				}
			}
		}
		if tok.val != "" {
			q.Terms = append(q.Terms, tok.val)
		}
	}
	return q
}

type lexToken struct {
	val    string
	quoted bool
	neg    bool
}

func lexQuery(raw string) []lexToken {
	var out []lexToken
	i, n := 0, len(raw)
	for i < n {
		for i < n && unicode.IsSpace(rune(raw[i])) {
			i++
		}
		if i >= n {
			break
		}
		neg := false
		if raw[i] == '-' && i+1 < n && !unicode.IsSpace(rune(raw[i+1])) {
			// Only treat leading '-' as negation when followed by a word/quote,
			// not "--flag" (keep "--session" as a literal search token).
			if raw[i+1] != '-' {
				neg = true
				i++
			}
		}
		if raw[i] == '"' {
			i++
			start := i
			for i < n && raw[i] != '"' {
				i++
			}
			val := strings.TrimSpace(raw[start:i])
			if i < n && raw[i] == '"' {
				i++
			}
			if val != "" {
				out = append(out, lexToken{val: val, quoted: true, neg: neg})
			}
			continue
		}
		start := i
		for i < n && !unicode.IsSpace(rune(raw[i])) {
			i++
		}
		val := strings.ReplaceAll(raw[start:i], `"`, "")
		if val != "" {
			out = append(out, lexToken{val: val, neg: neg})
		}
	}
	return out
}

func normalizeScope(s string) string {
	switch strings.ToLower(s) {
	case "title", "name":
		return "title"
	case "user", "you":
		return "user"
	case "chat":
		return "chat"
	case "assistant", "pi":
		return "assistant"
	case "tool", "tools":
		return "tool"
	default:
		return ""
	}
}

// parseDateSpec parses relative durations ("7d", "2w", "3mo", "1y", "24h")
// and ISO dates ("2026-11", "2026-11-15").
func parseDateSpec(s string, now time.Time) (time.Time, bool) {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "today" {
		y, m, d := now.Local().Date()
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location()), true
	}
	if low == "yesterday" {
		y, m, d := now.Local().AddDate(0, 0, -1).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location()), true
	}
	// Relative units: Nh, Nd, Nw, Nmo, Ny.
	for _, u := range []struct {
		suf string
		fn  func(int) time.Time
	}{
		{"mo", func(k int) time.Time { return now.AddDate(0, -k, 0) }},
		{"h", func(k int) time.Time { return now.Add(-time.Duration(k) * time.Hour) }},
		{"d", func(k int) time.Time { return now.AddDate(0, 0, -k) }},
		{"w", func(k int) time.Time { return now.AddDate(0, 0, -7*k) }},
		{"y", func(k int) time.Time { return now.AddDate(-k, 0, 0) }},
	} {
		if strings.HasSuffix(low, u.suf) {
			num := strings.TrimSuffix(low, u.suf)
			if k, err := strconv.Atoi(num); err == nil && k > 0 {
				return u.fn(k), true
			}
		}
	}
	for _, layout := range []string{"2006-01-02", "2006-01"} {
		if t, err := time.ParseInLocation(layout, low, now.Location()); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Terms splits a query into search terms (quotes stripped). Kept for backwards
// compatibility with callers and tests; highlights use ParseQuery().HighlightTerms().
func Terms(raw string) []string {
	var out []string
	for _, t := range strings.Fields(raw) {
		t = strings.ReplaceAll(t, `"`, "")
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// MatchExpr builds an FTS5 MATCH expression for plain terms (last term gets
// a prefix wildcard).
func MatchExpr(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = quote(t)
		if i == len(terms)-1 {
			parts[i] += "*"
		}
	}
	return strings.Join(parts, " ")
}

func quote(t string) string { return `"` + t + `"` }

// sanitizeFTSTokens splits a raw token into clean alphanumeric/underscore runs
// matching SQLite's unicode61 tokenizer, preventing punctuation-only tokens or
// FTS5 syntax errors.
func sanitizeFTSTokens(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			out = append(out, s[start:i])
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

type ftsAtom struct {
	expr   string // FTS5 atom, e.g. `"autoheader"*` or `"foo bar"`
	phrase bool
}

// buildAtoms converts parsed positive terms and explicit phrases into safe FTS5
// atoms. Prefix '*' is added to the last free-text term (len >= 2) and to
// earlier single-word terms of len >= 4 so typing feels incremental and
// prefixes like "auto" match "autoheader" while 1-char tokens like "c" (from
// "c++") never expand into `"c"*`.
func buildAtoms(pq ParsedQuery) []ftsAtom {
	var atoms []ftsAtom
	for _, p := range pq.Phrases {
		toks := sanitizeFTSTokens(p)
		if len(toks) > 0 {
			atoms = append(atoms, ftsAtom{expr: quote(strings.Join(toks, " ")), phrase: true})
		}
	}
	for i, t := range pq.Terms {
		toks := sanitizeFTSTokens(t)
		if len(toks) == 0 {
			continue
		}
		isLast := i == len(pq.Terms)-1
		if len(toks) == 1 {
			w := toks[0]
			expr := quote(w)
			if (isLast && len([]rune(w)) >= 2) || (!isLast && len([]rune(w)) >= 4) {
				expr += "*"
			}
			atoms = append(atoms, ftsAtom{expr: expr})
		} else {
			// Hyphenated / slash-separated token like "sewerai-primary" or "index.go"
			expr := quote(strings.Join(toks, " "))
			if isLast && len([]rune(toks[len(toks)-1])) >= 2 {
				expr += "*"
			}
			atoms = append(atoms, ftsAtom{expr: expr, phrase: true})
		}
	}
	return atoms
}

func buildExcludeExprs(excludes []string) []string {
	var out []string
	for _, ex := range excludes {
		toks := sanitizeFTSTokens(ex)
		if len(toks) > 0 {
			out = append(out, quote(strings.Join(toks, " ")))
		}
	}
	return out
}

func scopePrefix(scope string) string {
	switch scope {
	case "title":
		return "title : "
	case "user":
		return "user_text : "
	case "chat":
		return "{title project user_text summary assistant_text} : "
	case "assistant":
		return "assistant_text : "
	case "tool":
		return "tool_text : "
	default:
		return ""
	}
}

func joinAtoms(atoms []ftsAtom, op string, excludes []string, scope string) string {
	if len(atoms) == 0 {
		return ""
	}
	parts := make([]string, len(atoms))
	for i, a := range atoms {
		parts[i] = a.expr
	}
	core := strings.Join(parts, " "+op+" ")
	if sp := scopePrefix(scope); sp != "" {
		core = sp + "(" + core + ")"
	}
	for _, ex := range excludes {
		core += " NOT " + ex
	}
	return core
}

// ---------------------------------------------------------------------------
// Full-text search + unified relevance ranking
// ---------------------------------------------------------------------------

// Snippet markers emitted by FTS5; the UI converts them to highlights.
const (
	SnippetStart = "\x01"
	SnippetEnd   = "\x02"
)

// Hit is the per-session aggregate of a search.
type Hit struct {
	Seq       int64
	File      string
	Matches   int
	ByRole    map[string]int // user / assistant / toolResult / name / compaction
	Lines     []int          // matching JSONL lines, ascending
	Snippets  []string       // with markers, best-ranked first
	BestRank  float64        // lowest weighted session_docs bm25 (more negative = better)
	Relevance float64        // unified relevance in [0, 1]
	TermsHit  int            // how many query terms appear somewhere in the session
	TermCount int
	Phrase    bool // the whole query occurs as a phrase in chat/title
	NameHit   bool // a query term occurs in the session title
	TitleAll  bool // all query terms occur in the session title
	ProjectHit bool
	UserHit    bool
	SummaryHit bool
	FilesHit   bool
	AsstHit    bool
}

const (
	maxTurnScanRows = 6000
	maxSnippetHits  = 80
	maxSnippets     = 5
	orFallbackLimit = 100
)

// BlendScore combines relevance and behavioural importance into a single sort
// score used identically by both the CLI and TUI. Relevance leads; importance
// acts as a log-scaled tie-breaker so a mega-session with a body mention never
// overturns a session titled after the query.
func BlendScore(relevance, importance float64) float64 {
	return relevance * (1 + 0.25*math.Log1p(math.Max(0, importance)))
}

// Search runs a full-text + filter query at session level and enriches hits
// with per-role counts, matching line numbers, and snippets.
func (ix *Index) Search(raw string) ([]*Hit, error) {
	pq := ParseQuery(raw)
	if pq.Empty() {
		return nil, nil
	}

	allowed, hasFilter, err := ix.filterSeqs(pq)
	if err != nil {
		return nil, err
	}
	if hasFilter && len(allowed) == 0 {
		return nil, nil
	}

	atoms := buildAtoms(pq)
	excludes := buildExcludeExprs(pq.Exclude)

	// Filter-only query (e.g. "p:starkblast after:7d" with no text terms).
	if len(atoms) == 0 {
		if !hasFilter {
			return nil, nil
		}
		var out []*Hit
		for seq := range allowed {
			out = append(out, &Hit{
				Seq:       seq,
				ByRole:    map[string]int{},
				Relevance: 1.0,
			})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Seq > out[j].Seq })
		return out, nil
	}

	// Pass 1: session-level AND across all weighted columns (no turn limit!).
	andExpr := joinAtoms(atoms, "AND", excludes, pq.Scope)
	hits, err := ix.querySessionDocs(andExpr, len(atoms), true, allowed, hasFilter, 0)
	if err != nil {
		return nil, nil
	}

	// Pass 2: if multi-term AND found nothing, relax to OR ranked by term coverage.
	if len(hits) == 0 && len(atoms) > 1 {
		orExpr := joinAtoms(atoms, "OR", excludes, pq.Scope)
		hits, err = ix.querySessionDocs(orExpr, len(atoms), false, allowed, hasFilter, orFallbackLimit)
		if err != nil {
			return nil, nil
		}
		ix.computeSessionTermCoverage(hits, atoms, pq.Scope)
	}
	if len(hits) == 0 {
		return nil, nil
	}

	// Field-level signals on session_docs (each query is <1ms on ~1-3K rows).
	ix.probeFieldSignals(hits, atoms, pq)

	// Compute unified relevance score and sort best-first.
	scoreHits(hits)
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Relevance != hits[j].Relevance {
			return hits[i].Relevance > hits[j].Relevance
		}
		return hits[i].BestRank < hits[j].BestRank
	})

	// Enrich hits with turn-level ByRole counts, matching line numbers, and snippets.
	ix.enrichTurns(hits, atoms, excludes)
	return hits, nil
}

// querySessionDocs runs a weighted BM25 query over session_docs.
// Column weights: title=10, project=6, user=5, summary=3, files_cmds=2.5, assistant=1.5, tool=0.25.
func (ix *Index) querySessionDocs(matchExpr string, termCount int, allMatched bool, allowed map[int64]bool, hasFilter bool, limit int) ([]*Hit, error) {
	q := `SELECT rowid, bm25(session_docs, 10.0, 6.0, 5.0, 3.0, 2.5, 1.5, 0.25) AS rank
	      FROM session_docs WHERE session_docs MATCH ? ORDER BY rank`
	var args []any
	args = append(args, matchExpr)
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := ix.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Hit
	for rows.Next() {
		var seq int64
		var rank float64
		if err := rows.Scan(&seq, &rank); err != nil {
			return nil, err
		}
		if hasFilter && !allowed[seq] {
			continue
		}
		th := 0
		if allMatched {
			th = termCount
		}
		out = append(out, &Hit{
			Seq:       seq,
			ByRole:    map[string]int{},
			BestRank:  rank,
			TermCount: termCount,
			TermsHit:  th,
		})
	}
	return out, rows.Err()
}

func (ix *Index) computeSessionTermCoverage(hits []*Hit, atoms []ftsAtom, scope string) {
	bySeq := make(map[int64]*Hit, len(hits))
	for _, h := range hits {
		bySeq[h.Seq] = h
	}
	sp := scopePrefix(scope)
	for _, a := range atoms {
		expr := a.expr
		if sp != "" {
			expr = sp + "(" + expr + ")"
		}
		rows, err := ix.db.Query("SELECT rowid FROM session_docs WHERE session_docs MATCH ?", expr)
		if err != nil {
			continue
		}
		for rows.Next() {
			var seq int64
			if rows.Scan(&seq) == nil {
				if h := bySeq[seq]; h != nil {
					h.TermsHit++
				}
			}
		}
		rows.Close()
	}
}

func (ix *Index) probeFieldSignals(hits []*Hit, atoms []ftsAtom, pq ParsedQuery) {
	bySeq := make(map[int64]*Hit, len(hits))
	for _, h := range hits {
		bySeq[h.Seq] = h
	}
	orCore := joinAtoms(atoms, "OR", nil, "")
	andCore := joinAtoms(atoms, "AND", nil, "")

	probe := func(expr string, mark func(*Hit)) {
		if expr == "" {
			return
		}
		rows, err := ix.db.Query("SELECT rowid FROM session_docs WHERE session_docs MATCH ?", expr)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			if rows.Scan(&seq) == nil {
				if h := bySeq[seq]; h != nil {
					mark(h)
				}
			}
		}
	}

	probe("title : ("+andCore+")", func(h *Hit) { h.TitleAll = true; h.NameHit = true })
	if len(atoms) > 1 {
		probe("title : ("+orCore+")", func(h *Hit) { h.NameHit = true })
	}
	probe("project : ("+orCore+")", func(h *Hit) { h.ProjectHit = true })
	probe("user_text : ("+orCore+")", func(h *Hit) { h.UserHit = true })
	probe("summary : ("+orCore+")", func(h *Hit) { h.SummaryHit = true })
	probe("files_cmds : ("+orCore+")", func(h *Hit) { h.FilesHit = true })
	probe("assistant_text : ("+orCore+")", func(h *Hit) { h.AsstHit = true })

	// Phrase signal: ONLY in title / user / summary / assistant prose (never tool dumps!).
	if len(atoms) == 1 {
		for _, h := range hits {
			h.Phrase = h.NameHit || h.UserHit || h.SummaryHit || h.AsstHit
		}
	} else {
		var words []string
		for _, t := range pq.Terms {
			words = append(words, sanitizeFTSTokens(t)...)
		}
		if len(words) > 1 {
			pExpr := quote(strings.Join(words, " "))
			if len([]rune(words[len(words)-1])) >= 2 {
				pExpr += "*"
			}
			probe("{title user_text summary assistant_text} : "+pExpr, func(h *Hit) { h.Phrase = true })
		}
	}
}

func scoreHits(hits []*Hit) {
	if len(hits) == 0 {
		return
	}
	minRank, maxRank := hits[0].BestRank, hits[0].BestRank
	for _, h := range hits[1:] {
		if h.BestRank < minRank {
			minRank = h.BestRank
		}
		if h.BestRank > maxRank {
			maxRank = h.BestRank
		}
	}

	for _, h := range hits {
		bm25Norm := 1.0
		if len(hits) > 1 && maxRank != minRank {
			var ratio float64
			if minRank < 0 && maxRank <= 0 {
				ratio = h.BestRank / minRank
			} else {
				ratio = (maxRank - h.BestRank) / (maxRank - minRank)
			}
			bm25Norm = math.Max(0, math.Min(1, ratio))
		}

		coverage := 1.0
		if h.TermCount > 0 {
			r := float64(h.TermsHit) / float64(h.TermCount)
			coverage = r * r
		}

		// Tiered relevance prevents body-only matches from saturating at 1.0
		// and tying with full-title matches. Within each tier, weighted BM25
		// breaks ties smoothly.
		full := h.TermCount == 0 || h.TermsHit == h.TermCount
		chatHit := h.NameHit || h.UserHit || h.SummaryHit
		var rel float64
		switch {
		case h.TitleAll && full:
			rel = 0.88 + 0.12*bm25Norm
		case h.NameHit && full:
			rel = 0.68 + 0.16*bm25Norm
		case h.Phrase && h.TermCount > 1 && full && (h.UserHit || h.SummaryHit || h.AsstHit):
			rel = 0.62 + 0.18*bm25Norm
		case chatHit || (h.ProjectHit && h.AsstHit):
			rel = 0.32 + 0.30*bm25Norm
		case h.ProjectHit || h.FilesHit || h.AsstHit:
			rel = 0.18 + 0.24*bm25Norm
		default:
			// Tool output / thinking only: heavily penalized so stray ls or
			// git worktree dumps never outrank real matches.
			rel = 0.04 + 0.12*bm25Norm
		}
		rel *= coverage
		h.Relevance = math.Min(1.0, math.Max(0.01, rel))
	}
}

// filterSeqs evaluates metadata filters (project, file, date range) and
// returns the set of allowed session seqs.
func (ix *Index) filterSeqs(pq ParsedQuery) (map[int64]bool, bool, error) {
	if pq.Project == "" && pq.File == "" && pq.After.IsZero() && pq.Before.IsZero() {
		return nil, false, nil
	}
	var conds []string
	var args []any
	if pq.Project != "" {
		conds = append(conds, "lower(cwd) LIKE ?")
		args = append(args, "%"+strings.ToLower(pq.Project)+"%")
	}
	if !pq.After.IsZero() {
		conds = append(conds, "modified_ms >= ?")
		args = append(args, pq.After.UnixMilli())
	}
	if !pq.Before.IsZero() {
		conds = append(conds, "modified_ms <= ?")
		args = append(args, pq.Before.UnixMilli())
	}
	if pq.File != "" {
		conds = append(conds, "seq IN (SELECT DISTINCT seq FROM files WHERE lower(path) LIKE ?)")
		args = append(args, "%"+strings.ToLower(pq.File)+"%")
	}
	q := "SELECT seq FROM sessions"
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := ix.db.Query(q, args...)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, true, err
		}
		out[seq] = true
	}
	return out, true, rows.Err()
}

// enrichTurns scans turns in a single FTS pass to populate per-role hit counts
// and matching lines, then fetches highlighted snippets in one batched query
// for the top hits (preferring user/title/assistant turns over tool output).
func (ix *Index) enrichTurns(hits []*Hit, atoms []ftsAtom, excludes []string) {
	bySeq := make(map[int64]*Hit, len(hits))
	for _, h := range hits {
		bySeq[h.Seq] = h
	}

	// Best snippet candidate rowid per session (preferring chat roles and same-turn AND matches).
	type cand struct {
		rowid    int64
		priority int
	}
	bestCand := map[int64]cand{}
	consider := func(seq, rowid int64, role string, sameTurn bool) {
		p := rolePriority(role)
		if sameTurn {
			p += 10
		}
		if cur, ok := bestCand[seq]; !ok || p > cur.priority {
			bestCand[seq] = cand{rowid: rowid, priority: p}
		}
	}

	hadSameTurn := map[int64]bool{}
	scanTurnsExpr := func(expr string, sameTurn bool, onlyMissing bool) {
		if expr == "" {
			return
		}
		rows, err := ix.db.Query("SELECT rowid, role FROM turns WHERE turns MATCH ? LIMIT ?", expr, maxTurnScanRows)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var rowid int64
			var role string
			if rows.Scan(&rowid, &role) != nil {
				continue
			}
			seq, line := rowid>>LineBits, int(rowid&(1<<LineBits-1))
			h := bySeq[seq]
			if h == nil {
				continue
			}
			if onlyMissing && hadSameTurn[seq] {
				continue
			}
			if sameTurn {
				hadSameTurn[seq] = true
			}
			h.Matches++
			h.ByRole[role]++
			h.Lines = append(h.Lines, line)
			consider(seq, rowid, role, sameTurn)
		}
	}

	andExpr := joinAtoms(atoms, "AND", excludes, "")
	orExpr := joinAtoms(atoms, "OR", excludes, "")

	// First scan same-turn AND hits (most precise lines/snippets).
	scanTurnsExpr(andExpr, true, false)
	// For cross-turn multi-word matches that had no single turn containing all
	// terms, do a bounded OR scan when the candidate set is focused (skip on
	// very broad queries like "sewerai contract review" where an OR scan across
	// tens of thousands of turns would dominate latency; detail/CLI fetch
	// snippets directly by session rowid range in <1ms).
	if len(atoms) > 1 && len(hits) <= 120 {
		topCheck := min(len(hits), maxSnippetHits)
		missing := false
		for _, h := range hits[:topCheck] {
			if h.Matches == 0 {
				missing = true
				break
			}
		}
		if missing {
			scanTurnsExpr(orExpr, false, true)
		}
	}

	for _, h := range hits {
		if len(h.Lines) > 1 {
			sort.Ints(h.Lines)
		}
	}

	// Fetch highlighted snippets in one batched query for the top hits.
	topN := min(len(hits), maxSnippetHits)
	var rowids []any
	rowidToSeq := map[int64]int64{}
	for _, h := range hits[:topN] {
		if c, ok := bestCand[h.Seq]; ok {
			rowids = append(rowids, c.rowid)
			rowidToSeq[c.rowid] = h.Seq
		}
	}
	if len(rowids) == 0 {
		return
	}
	snipExpr := orExpr
	if snipExpr == "" {
		snipExpr = andExpr
	}
	args := make([]any, 0, len(rowids)+3)
	args = append(args, SnippetStart, SnippetEnd, snipExpr)
	args = append(args, rowids...)
	rows, err := ix.db.Query(
		"SELECT rowid, snippet(turns, 0, ?, ?, '…', 14) FROM turns WHERE turns MATCH ? AND rowid IN ("+placeholders(len(rowids))+")",
		args...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var rowid int64
		var snip string
		if rows.Scan(&rowid, &snip) != nil {
			continue
		}
		snip = strings.TrimSpace(snip)
		if snip == "" {
			continue
		}
		if seq, ok := rowidToSeq[rowid]; ok {
			if h := bySeq[seq]; h != nil && len(h.Snippets) < maxSnippets {
				h.Snippets = append(h.Snippets, snip)
			}
		}
	}
}

// SessionMatchLines lazily finds matching line numbers for one session using
// a direct B-tree rowid range scan (sub-millisecond regardless of corpus size).
func (ix *Index) SessionMatchLines(seq int64, raw string) []int {
	terms := highlightLowerTerms(raw)
	if len(terms) == 0 {
		return nil
	}
	turns, err := ix.Turns(seq)
	if err != nil {
		return nil
	}
	var lines []int
	for _, t := range turns {
		low := strings.ToLower(t.Text)
		for _, term := range terms {
			if strings.Contains(low, term) {
				lines = append(lines, t.Line)
				break
			}
		}
	}
	return lines
}

// SessionSnippet fetches a single best highlighted snippet for one session
// using a direct B-tree rowid range scan (<1ms even on common terms).
func (ix *Index) SessionSnippet(seq int64, raw string) string {
	terms := highlightLowerTerms(raw)
	if len(terms) == 0 {
		return ""
	}
	turns, err := ix.Turns(seq, session.RoleUser, session.RoleName, session.RoleCompaction, session.RoleAssistant)
	if err != nil {
		return ""
	}
	bestScore, bestText, bestPos := -1, "", 0
	for _, t := range turns {
		low := strings.ToLower(t.Text)
		hits, firstPos := 0, -1
		for _, term := range terms {
			if idx := strings.Index(low, term); idx >= 0 {
				hits++
				if firstPos < 0 || idx < firstPos {
					firstPos = idx
				}
			}
		}
		if hits == 0 {
			continue
		}
		sc := hits*10 + rolePriority(t.Role)
		if sc > bestScore {
			bestScore, bestText, bestPos = sc, t.Text, firstPos
		}
	}
	if bestText == "" {
		return ""
	}
	return buildSnippet(bestText, bestPos, terms)
}

func highlightLowerTerms(raw string) []string {
	var out []string
	for _, t := range ParseQuery(raw).HighlightTerms() {
		for _, tok := range sanitizeFTSTokens(t) {
			out = append(out, strings.ToLower(tok))
		}
	}
	return out
}

func buildSnippet(text string, matchPos int, terms []string) string {
	start := max(0, matchPos-40)
	for start > 0 && start < len(text) && text[start]&0xC0 == 0x80 {
		start--
	}
	if start > 0 {
		if sp := strings.IndexByte(text[start:], ' '); sp >= 0 && sp < 20 {
			start += sp + 1
		}
	}
	end := min(len(text), start+140)
	end = len(cutUTF8(text, end))
	win := text[start:end]
	// Mark first occurrence of each matching term.
	for _, term := range terms {
		low := strings.ToLower(win)
		if i := strings.Index(low, term); i >= 0 && i+len(term) <= len(win) {
			win = win[:i] + SnippetStart + win[i:i+len(term)] + SnippetEnd + win[i+len(term):]
		}
	}
	if start > 0 {
		win = "…" + win
	}
	if end < len(text) {
		win += "…"
	}
	return win
}

func rolePriority(role string) int {
	switch role {
	case session.RoleUser:
		return 5
	case session.RoleName:
		return 4
	case session.RoleCompaction:
		return 3
	case session.RoleAssistant:
		return 2
	case session.RoleCustom:
		return 1
	default:
		return 0
	}
}
