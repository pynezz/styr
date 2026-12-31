package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// Finding is one private term in one place. Excerpt is always redacted.
type Finding struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Line    int    `json:"line"` // 0 when the file name itself matches
	Col     int    `json:"col"`
	TermID  string `json:"term_id"`
	Label   string `json:"label"`
	Scope   string `json:"scope"`
	Excerpt string `json:"excerpt"`
	Commit  string `json:"commit,omitempty"`

	text  string // matched text
	line  string
	inMsg bool
}

// MessagePath is the pseudo path used for commit messages.
const MessagePath = "(commit message)"

type scanner struct {
	terms  []Term
	allows map[string]bool
	salt   string
	out    []Finding
	seen   map[string]int
}

func (s *Store) scanner() (*scanner, error) {
	terms, err := s.Terms()
	if err != nil {
		return nil, err
	}
	f, err := load(s.path)
	if err != nil {
		return nil, err
	}
	sc := &scanner{terms: terms, allows: map[string]bool{}, salt: f.Salt, seen: map[string]int{}}
	for _, a := range f.Allows {
		sc.allows[a.Key] = true
	}
	return sc, nil
}

// line checks one line. Every match on it is blanked in the excerpt, so a
// finding for one term never shows another.
func (sc *scanner) line(path string, n int, commit string, line []byte) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	type hit struct {
		t    *Term
		a, b int
	}
	var hits []hit
	for i := range sc.terms {
		t := &sc.terms[i]
		for _, m := range t.find(line) {
			hits = append(hits, hit{t, m[0], m[1]})
		}
	}
	if len(hits) == 0 {
		return
	}
	mask := make([]bool, len(line))
	for _, h := range hits {
		for i := h.a; i < h.b; i++ {
			mask[i] = true
		}
	}
	covered := map[[2]int]bool{}
	for _, h := range hits {
		if covered[[2]int{h.a, h.b}] { // two rules, same text: report once
			continue
		}
		covered[[2]int{h.a, h.b}] = true
		if sc.allows[allowKey(sc.salt, "line", h.t.ID, path, string(line))] ||
			sc.allows[allowKey(sc.salt, "file", h.t.ID, path, "")] {
			continue
		}
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%d\x00%d\x00%s", sc.salt, commit, path, n, h.a, h.t.ID))
		sc.out = append(sc.out, Finding{ID: hex.EncodeToString(sum[:8]), Path: path, Line: n, Col: h.a + 1,
			TermID: h.t.ID, Label: h.t.Label, Scope: h.t.Scope, Commit: commit,
			Excerpt: excerpt(line, mask, h.a), text: string(line[h.a:h.b]), line: string(line)})
	}
}

func excerpt(line []byte, mask []bool, at int) string {
	from, to := max(0, at-60), min(len(line), at+100)
	var b strings.Builder
	if from > 0 {
		b.WriteString("…")
	}
	for i := from; i < to; {
		if mask[i] {
			b.WriteString("█████")
			for i < to && mask[i] {
				i++
			}
			continue
		}
		j := i
		for j < to && !mask[j] {
			j++
		}
		b.WriteString(strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if r < 32 || r == 0xFFFD {
				return '·'
			}
			return r
		}, string(line[i:j])))
		i = j
	}
	if to < len(line) {
		b.WriteString("…")
	}
	return strings.TrimSpace(b.String())
}

// diffArgs neutralises user config and attributes that could hide content
// from the scan: external diff drivers, textconv filters and binary marks.
var diffArgs = []string{"-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--text", "--no-renames",
	"--ignore-submodules=none", "--src-prefix=a/", "--dst-prefix=b/", "--no-relative", "--diff-filter=ACMRT", "--output-indicator-new=+", "--output-indicator-old=-"}

// Staged scans the lines a commit would add, read from the index rather than
// the working tree, so what is checked is exactly what would be committed.
func (s *Store) Staged() ([]Finding, error) {
	sc, err := s.scanner()
	if err != nil {
		return nil, err
	}
	b, err := s.repo.Bytes(append([]string{"diff", "--cached"}, diffArgs...)...)
	if err != nil {
		return nil, err
	}
	return sc.out, sc.patch(b, "")
}

// Range scans what each commit in a range adds, including messages. args are
// passed to git rev-list, for example "main..topic" or "HEAD --not --remotes".
func (s *Store) Range(args ...string) ([]Finding, error) {
	sc, err := s.scanner()
	if err != nil {
		return nil, err
	}
	list, err := s.repo.Line(append([]string{"rev-list", "--reverse"}, args...)...)
	if err != nil {
		return nil, err
	}
	for _, c := range strings.Fields(list) {
		msg, err := s.repo.Bytes("log", "-1", "--format=%B", c)
		if err != nil {
			return nil, err
		}
		for i, l := range bytes.Split(msg, []byte("\n")) {
			sc.line(MessagePath, i+1, c, l)
		}
		// -m shows merges against each parent, so content introduced while
		// resolving a conflict is scanned too.
		b, err := s.repo.Bytes(append([]string{"diff-tree", "-r", "-p", "-m", "--root", "--no-commit-id"}, append(diffArgs, c)...)...)
		if err != nil {
			return nil, err
		}
		if err := sc.patch(b, c); err != nil {
			return nil, err
		}
	}
	return dedupe(sc.out), nil
}

func dedupe(in []Finding) []Finding {
	seen := map[string]bool{}
	var out []Finding
	for _, f := range in {
		if !seen[f.ID] {
			seen[f.ID] = true
			out = append(out, f)
		}
	}
	return out
}

// patch walks a unified diff. It counts hunk lines instead of trusting
// prefixes, because an added line can itself look like a file header.
func (sc *scanner) patch(b []byte, commit string) error {
	var path string
	var del, add, ln int
	for len(b) > 0 {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			line, b = b, nil
		}
		if del > 0 || add > 0 {
			switch {
			case len(line) > 0 && line[0] == '+':
				sc.line(path, ln, commit, line[1:])
				ln++
				add--
			case len(line) > 0 && line[0] == '-':
				del--
			case len(line) > 0 && line[0] == '\\':
			default:
				return errors.New("could not parse the diff, so the commit cannot be checked")
			}
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("diff --git ")):
			path = headerPath(string(line[len("diff --git "):]))
			if path == "" {
				return errors.New("could not read a file name in the diff, so the commit cannot be checked")
			}
			sc.line(path, 0, commit, []byte(path))
		case bytes.HasPrefix(line, []byte("@@ ")):
			f := strings.Fields(string(line))
			if len(f) < 3 {
				return errors.New("could not parse a diff hunk")
			}
			_, del = span(f[1])
			ln, add = span(f[2])
		}
	}
	return nil
}

func span(s string) (start, n int) {
	a, c, ok := strings.Cut(s[1:], ",")
	start, _ = strconv.Atoi(a)
	n = 1
	if ok {
		n, _ = strconv.Atoi(c)
	}
	return
}

// headerPath reads "a/x b/x". Renames are off, so both halves are equal.
func headerPath(s string) string {
	if strings.HasPrefix(s, `"`) {
		q, err := strconv.QuotedPrefix(s)
		if err != nil {
			return ""
		}
		u, err := strconv.Unquote(q)
		if err != nil || len(u) < 2 {
			return ""
		}
		return u[2:]
	}
	half := (len(s) - 1) / 2
	if half < 2 || len(s) != 2*half+1 || s[2:half] != s[half+3:] {
		return ""
	}
	return s[2:half]
}

// All scans every file git would consider part of the project right now.
func (s *Store) All() ([]Finding, error) {
	sc, err := s.scanner()
	if err != nil {
		return nil, err
	}
	files, err := s.repo.Files()
	if err != nil {
		return nil, err
	}
	for _, p := range files {
		sc.line(p, 0, "", []byte(p))
		full, err := s.repo.SafePath(p)
		if err != nil {
			continue
		}
		st, err := os.Lstat(full)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 20<<20 {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		for i, l := range bytes.Split(b, []byte("\n")) {
			sc.line(p, i+1, "", l)
		}
	}
	return sc.out, nil
}

// Text scans free text, such as a commit message.
func (s *Store) Text(name string, b []byte) ([]Finding, error) {
	sc, err := s.scanner()
	if err != nil {
		return nil, err
	}
	for i, l := range bytes.Split(b, []byte("\n")) {
		sc.line(name, i+1, "", l)
	}
	return sc.out, nil
}

// AllowFinding records a manual exception for a finding.
func (s *Store) AllowFinding(f Finding, wholeFile bool, note string) error {
	return s.update(false, func(d *file) error {
		scope, line := "line", f.line
		if wholeFile {
			scope, line = "file", ""
		}
		k := allowKey(d.Salt, scope, f.TermID, f.Path, line)
		for _, a := range d.Allows {
			if a.Key == k {
				return nil
			}
		}
		d.Allows = append(d.Allows, Allow{Key: k, Label: f.Label, Path: f.Path, Scope: scope, Note: note, Created: time.Now().UTC()})
		return nil
	})
}

// Fix modes.
const (
	Mask       = "mask"        // replace the text with a placeholder
	Remove     = "remove"      // delete the text
	RemoveLine = "remove-line" // delete the whole line
)

// Placeholder is what masked text becomes.
func Placeholder(label string) string { return "[private:" + label + "]" }

// Fix masks or removes a finding everywhere in its file, both in the working
// tree and in what is staged, and keeps the original value as a private term
// so it is caught from now on.
func (s *Store) Fix(f Finding, mode string) (Term, error) {
	if f.Commit != "" {
		return Term{}, errors.New("this is already in a commit: amend or rebase that commit, styr does not rewrite history")
	}
	if f.Line == 0 {
		return Term{}, errors.New("the file name itself contains the term: rename the file")
	}
	if f.Path == MessagePath {
		return Term{}, errors.New("edit the commit message instead")
	}
	if mode != Mask && mode != Remove && mode != RemoveLine {
		return Term{}, fmt.Errorf("unknown action %q", mode)
	}
	full, err := s.repo.SafePath(f.Path)
	if err != nil {
		return Term{}, err
	}
	// Store first: if anything below fails, the value is still guarded.
	t := Term{Label: f.Label, Value: f.text, Origin: mode}
	for _, o := range mustTerms(s) {
		if o.ID == f.TermID {
			t.Word, t.Case = o.Word, o.Case
			if !o.Regex && o.Scope != "env" {
				t = o
			}
		}
	}
	if t.ID == "" {
		if t, err = s.Add(t, false); err != nil {
			return t, err
		}
	}
	if err := t.compile(); err != nil {
		return t, err
	}
	apply := func(b []byte) []byte { return rewrite(b, &t, mode) }

	if entry, err := s.repo.Z("ls-files", "-s", "-z", "--", ":(literal)"+f.Path); err == nil && len(entry) == 1 {
		meta := strings.Fields(strings.SplitN(entry[0], "\t", 2)[0]) // mode sha stage
		if len(meta) == 3 && meta[0] != "160000" {
			old, err := s.repo.Bytes("cat-file", "blob", meta[1])
			if err != nil {
				return t, err
			}
			if now := apply(old); !bytes.Equal(old, now) {
				sha, err := s.repo.Input(now, "hash-object", "-w", "--stdin")
				if err != nil {
					return t, err
				}
				info := meta[0] + "," + strings.TrimSpace(string(sha)) + "," + f.Path
				if _, err := s.repo.Bytes("update-index", "--cacheinfo", info); err != nil {
					return t, err
				}
			}
		}
	}
	st, err := os.Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	if !st.Mode().IsRegular() {
		return t, nil
	}
	old, err := os.ReadFile(full)
	if err != nil {
		return t, err
	}
	if now := apply(old); !bytes.Equal(old, now) {
		return t, gitx.WriteFile(full, now, st.Mode().Perm())
	}
	return t, nil
}

func mustTerms(s *Store) []Term { t, _ := s.Terms(); return t }

func rewrite(b []byte, t *Term, mode string) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i+1], b[i+1:]
		} else {
			line, b = b, nil
		}
		body := bytes.TrimRight(line, "\r\n")
		hits := t.find(body)
		if len(hits) == 0 {
			out.Write(line)
			continue
		}
		if mode == RemoveLine {
			continue
		}
		pos := 0
		for _, h := range hits {
			out.Write(body[pos:h[0]])
			if mode == Mask {
				out.WriteString(Placeholder(t.Label))
			}
			pos = h[1]
		}
		out.Write(body[pos:])
		out.Write(line[len(body):])
	}
	return out.Bytes()
}

// Redact replaces every private term in s with its placeholder. It is used for
// anything styr displays or stores that came from somewhere else.
func (s *Store) Redact(text string) string {
	terms, err := s.Terms()
	if err != nil {
		return "[redaction unavailable]"
	}
	for i := range terms {
		lines := strings.Split(text, "\n")
		for n, l := range lines {
			if len(terms[i].find([]byte(l))) > 0 {
				lines[n] = strings.TrimSuffix(string(rewrite([]byte(l), &terms[i], Mask)), "\n")
			}
		}
		text = strings.Join(lines, "\n")
	}
	return text
}
