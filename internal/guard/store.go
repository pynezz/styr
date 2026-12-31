// Package guard keeps private terms out of git history. Terms are stored under
// the repository's own .git directory (and, for terms that apply everywhere,
// in the user's config directory), so the list itself can never be committed.
package guard

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// Term is one private value, or a pattern that matches private values.
type Term struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"` // safe to print: used in messages and placeholders
	Value   string    `json:"value"`
	Regex   bool      `json:"regex,omitempty"`
	Case    bool      `json:"case_sensitive,omitempty"`
	Word    bool      `json:"whole_word,omitempty"`
	Origin  string    `json:"origin,omitempty"` // manual, mask, remove
	Created time.Time `json:"created"`
	Scope   string    `json:"-"` // project, global, env, builtin

	re *regexp.Regexp
}

// Allow is a manual exception. Only a hash of the matched text is stored.
type Allow struct {
	Key     string    `json:"key"`
	Label   string    `json:"label"`
	Path    string    `json:"path"`
	Scope   string    `json:"scope"` // line or file
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
}

type file struct {
	Version int     `json:"version"`
	Salt    string  `json:"salt"`
	Terms   []Term  `json:"terms"`
	Allows  []Allow `json:"allows,omitempty"`
}

// Store is the set of terms that applies to one repository.
type Store struct {
	repo   *gitx.Repo
	path   string // project file, inside .git
	global string
}

var mu sync.Mutex // serialises read-modify-write within this process

// ConfigDir is styr's per-user configuration directory.
func ConfigDir() string {
	if d := os.Getenv("STYR_CONFIG_DIR"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(d, "styr")
}

// Open returns the store for a repository. Worktrees share one store.
func Open(r *gitx.Repo) (*Store, error) {
	common, err := r.CommonDir()
	if err != nil {
		return nil, err
	}
	return &Store{repo: r, path: filepath.Join(common, "styr", "private-terms.json"),
		global: filepath.Join(ConfigDir(), "private-terms.json")}, nil
}

// Path is where the project's terms are stored.
func (s *Store) Path() string { return s.path }

// GlobalPath is where terms for every project are stored.
func (s *Store) GlobalPath() string { return s.global }

func load(path string) (*file, error) {
	f := &file{Version: 1}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, f); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return f, nil
}

func save(path string, f *file) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := gitx.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func (s *Store) update(global bool, fn func(*file) error) error {
	mu.Lock()
	defer mu.Unlock()
	p := s.path
	if global {
		p = s.global
	}
	f, err := load(p)
	if err != nil {
		return err
	}
	// The salt must exist before fn runs: exception keys are derived from it.
	if f.Salt == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		f.Salt = hex.EncodeToString(b)
	}
	if err := fn(f); err != nil {
		return err
	}
	return save(p, f)
}

func (t *Term) compile() error {
	expr := t.Value
	if !t.Regex {
		// Any run of whitespace in the term matches any run in the text.
		parts := strings.Fields(t.Value)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		expr = strings.Join(parts, `\s+`)
	}
	if expr == "" {
		return errors.New("a private term cannot be empty")
	}
	if t.Word {
		expr = `(?:^|[^\pL\pN_])(` + expr + `)(?:$|[^\pL\pN_])`
	} else {
		expr = `(` + expr + `)`
	}
	if !t.Case {
		expr = `(?i)` + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return fmt.Errorf("pattern does not compile: %w", err)
	}
	if re.MatchString("") {
		return errors.New("pattern matches empty text, so it would flag every line")
	}
	t.re = re
	return nil
}

// find returns the byte ranges of every match in line.
func (t *Term) find(line []byte) [][2]int {
	var out [][2]int
	for pos := 0; pos <= len(line); {
		m := t.re.FindSubmatchIndex(line[pos:])
		if m == nil {
			break
		}
		a, b := pos+m[2], pos+m[3]
		if b <= a {
			pos = pos + m[1] + 1
			continue
		}
		if t.Scope != "builtin" || !placeholderValue(line[a:b]) {
			out = append(out, [2]int{a, b})
		}
		pos = b // keep the trailing delimiter: it can lead the next match
	}
	return out
}

var labelRe = regexp.MustCompile(`[^a-z0-9-]+`)

// CleanLabel makes a label safe for messages and placeholders.
func CleanLabel(s string) string {
	s = strings.Trim(labelRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-"), "-")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Add stores a term. Without a label it gets a neutral one, because the label
// is what appears in terminals, logs and placeholders.
func (s *Store) Add(t Term, global bool) (Term, error) {
	t.Value = strings.TrimSpace(t.Value)
	if err := t.compile(); err != nil {
		return t, err
	}
	if !t.Regex && len([]rune(t.Value)) < 3 {
		return t, errors.New("a private term needs at least 3 characters")
	}
	t.Label = CleanLabel(t.Label)
	if t.Label != "" && !t.Regex && t.re.MatchString(t.Label) {
		return t, errors.New("the label contains the private term, and labels are printed in messages")
	}
	err := s.update(global, func(f *file) error {
		for _, o := range f.Terms {
			if o.Value == t.Value && o.Regex == t.Regex {
				t = o
				return nil
			}
		}
		base := t.Label
		if base == "" {
			base = "term"
		}
		used := map[string]bool{}
		for _, o := range f.Terms {
			used[o.Label] = true
		}
		label := base
		if t.Label == "" {
			label = base + "-1"
		}
		for i := 2; used[label]; i++ {
			label = fmt.Sprintf("%s-%d", base, i)
		}
		t.Label, t.ID, t.Created = label, newID(), time.Now().UTC()
		if t.Origin == "" {
			t.Origin = "manual"
		}
		f.Terms = append(f.Terms, t)
		return nil
	})
	t.Scope = "project"
	if global {
		t.Scope = "global"
	}
	return t, err
}

// Delete removes a term by id from either file.
func (s *Store) Delete(id string) error {
	found := false
	for _, global := range []bool{false, true} {
		p := s.path
		if global {
			p = s.global
		}
		f, err := load(p)
		if err != nil {
			return err
		}
		has := false
		for _, t := range f.Terms {
			has = has || t.ID == id
		}
		if !has {
			continue
		}
		found = true
		if err := s.update(global, func(f *file) error {
			keep := f.Terms[:0]
			for _, t := range f.Terms {
				if t.ID != id {
					keep = append(keep, t)
				}
			}
			f.Terms = keep
			return nil
		}); err != nil {
			return err
		}
	}
	if !found {
		return errors.New("no such term")
	}
	return nil
}

// Terms returns everything that applies: project, global, env files, builtin.
func (s *Store) Terms() ([]Term, error) {
	var out []Term
	for _, src := range []struct{ path, scope string }{{s.path, "project"}, {s.global, "global"}} {
		f, err := load(src.path)
		if err != nil {
			return nil, err
		}
		for _, t := range f.Terms {
			t.Scope = src.scope
			if err := t.compile(); err != nil {
				return nil, fmt.Errorf("term %s: %w", t.Label, err)
			}
			out = append(out, t)
		}
	}
	env, err := s.envTerms()
	if err != nil {
		return nil, err
	}
	return append(append(out, env...), builtins...), nil
}

var secretKey = regexp.MustCompile(`(?i)(secret|token|passw|passphrase|api_?key|private|credential|auth|_key$|_dsn$|_pwd$)`)

// envTerms guards the values in the project's env files, so a value copied
// from .env into source code is caught without listing it twice. In
// .env.private every value counts; elsewhere only keys that look secret.
func (s *Store) envTerms() ([]Term, error) {
	// Linked worktrees do not contain ignored files, so look in the main one.
	root := s.repo.Dir
	if common, err := s.repo.CommonDir(); err == nil && filepath.Base(common) == ".git" {
		root = filepath.Dir(common)
	}
	names, _ := filepath.Glob(filepath.Join(root, ".env*"))
	sort.Strings(names)
	var out []Term
	for _, n := range names {
		base := filepath.Base(n)
		if strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".template") {
			continue
		}
		st, err := os.Stat(n)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			continue
		}
		b, err := os.ReadFile(n)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s, so its values cannot be guarded: %w", base, err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
			k, v, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if len(v) > 1 && (v[0] == '"' || v[0] == '\'') {
				if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
					v = v[1 : end+1]
				}
			} else if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
			min := 8
			if base == ".env.private" {
				min = 3
			} else if !secretKey.MatchString(k) {
				continue
			}
			if len([]rune(v)) < min || placeholderValue([]byte(v)) {
				continue
			}
			t := Term{ID: "env:" + base + ":" + k, Label: CleanLabel(k), Value: v, Case: true, Scope: "env", Origin: base}
			if t.compile() == nil {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

var fakeRe = regexp.MustCompile(`(?i)example|changeme|change-me|your[-_]|placeholder|dummy|xxxx|<[^>]*>|\$\{`)

func placeholderValue(b []byte) bool { return fakeRe.Match(b) }

func builtin(label, expr string) Term {
	t := Term{ID: "builtin:" + label, Label: label, Value: expr, Regex: true, Case: true, Scope: "builtin", Origin: "styr"}
	if err := t.compile(); err != nil {
		panic(err)
	}
	return t
}

// builtins are credential formats with a fixed prefix, chosen because they
// almost never match by accident.
var builtins = []Term{
	builtin("private-key", `-----BEGIN (?:[A-Z]+ )*PRIVATE KEY(?: BLOCK)?-----`),
	builtin("aws-access-key", `\b(?:AKIA|ASIA)[A-Z2-7]{16}\b`),
	builtin("github-token", `\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})\b`),
	builtin("gitlab-token", `\bglpat-[A-Za-z0-9_-]{20,}`),
	builtin("slack-token", `\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	builtin("anthropic-key", `\bsk-ant-[A-Za-z0-9_-]{20,}`),
	builtin("openai-key", `\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,}T3BlbkFJ[A-Za-z0-9_-]{20,}`),
	builtin("google-api-key", `\bAIza[A-Za-z0-9_-]{35}`),
	builtin("stripe-key", `\b[rs]k_live_[A-Za-z0-9]{20,}`),
	builtin("npm-token", `\bnpm_[A-Za-z0-9]{36}\b`),
	builtin("age-secret-key", `\bAGE-SECRET-KEY-1[A-Z0-9]{58}\b`),
}

// allowKey hashes the parts of a finding with the store's salt, so the
// exception list does not reveal what was allowed.
func allowKey(salt, scope, term, path, line string) string {
	h := sha256.New()
	for _, p := range []string{salt, scope, term, path, line} {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Allows lists manual exceptions.
func (s *Store) Allows() ([]Allow, error) {
	f, err := load(s.path)
	if err != nil {
		return nil, err
	}
	return f.Allows, nil
}

// Revoke removes an exception.
func (s *Store) Revoke(key string) error {
	return s.update(false, func(f *file) error {
		keep := f.Allows[:0]
		for _, a := range f.Allows {
			if a.Key != key {
				keep = append(keep, a)
			}
		}
		if len(keep) == len(f.Allows) {
			return errors.New("no such exception")
		}
		f.Allows = keep
		return nil
	})
}
