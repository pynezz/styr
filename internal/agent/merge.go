package agent

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
)

// file reads a plain file from a commit.
func (m *Manager) file(rev, name string) (text, mode string, ok bool) {
	z, err := m.repo.Z("ls-tree", "-z", rev, "--", name)
	if err != nil || len(z) != 1 {
		return "", "", false
	}
	f := strings.Fields(z[0]) // mode type hash name
	if len(f) < 4 || !strings.HasPrefix(f[0], "100") {
		return "", "", false
	}
	b, err := m.repo.Bytes("cat-file", "blob", f[2])
	return string(b), f[0], err == nil
}

// logged finds what a branch added to the changelog since base. The name is
// empty if it added nothing, or did more to the file than add.
func (m *Manager) logged(base, branch string) (name string, entries []project.Entry) {
	for _, n := range project.ChangelogNames {
		if text, _, ok := m.file(branch, n); ok {
			old, _, _ := m.file(base, n)
			if e, ok := project.NewEntries(old, text); ok && len(e) > 0 {
				return n, e
			}
			break
		}
	}
	return "", nil
}

// mergeable checks what git would not: staged work and private terms.
func (m *Manager) mergeable(run *Run) (*guard.Store, error) {
	// Unstaged work elsewhere is fine: git refuses on its own if the merge
	// would overwrite any of it.
	staged, err := m.repo.Line("diff", "--cached", "--name-only")
	if err != nil {
		return nil, err
	}
	if staged != "" {
		return nil, errors.New("commit or unstage your staged changes before merging")
	}
	store, err := guard.Open(m.repo)
	if err != nil {
		return nil, err
	}
	found, err := store.Range("HEAD.." + run.Branch)
	if err != nil {
		return nil, err
	}
	if len(found) > 0 {
		return nil, fmt.Errorf("the branch %s contains private terms (%s at %s:%d), so it cannot be merged", run.Branch, found[0].Label, found[0].Path, found[0].Line)
	}
	return store, nil
}

// merge brings a run into the current branch. If head is given, that is the
// only commit it may be merged into.
func (m *Manager) merge(run *Run, head string) error {
	m.mergeMu.Lock()
	defer m.mergeMu.Unlock()
	store, err := m.mergeable(run)
	if err != nil {
		return err
	}
	if head != "" {
		if now, err := m.repo.Line("rev-parse", "HEAD"); err != nil || now != head {
			return errors.New("the tests passed, but your branch moved on in the meantime, so press merge once more")
		}
	}
	base, err := m.repo.Line("merge-base", "HEAD", run.Branch)
	if err != nil {
		return err
	}
	msg := "Merge agent run " + run.ID
	name, entries := m.logged(base, run.Branch)
	ours, mode, ok := "", "", false
	if name != "" {
		old, _, _ := m.file(base, name)
		ours, mode, ok = m.file("HEAD", name)
		ok = ok && ours != old
	}
	if !ok { // nobody else touched the changelog
		if _, err := m.repo.Bytes("merge", "--no-ff", "-q", "-m", msg, run.Branch); err != nil {
			return m.undo(run, store, err)
		}
		return nil
	}
	if _, err := m.repo.Bytes("merge", "--no-ff", "--no-commit", "-q", run.Branch); err != nil {
		if left, lerr := m.unmerged(); lerr != nil || len(left) != 1 || left[0] != name {
			return m.undo(run, store, err)
		}
	}
	if err := put(m.repo, name, mode, project.AddEntries(ours, entries)); err != nil {
		return m.undo(run, store, err)
	}
	if _, err := m.repo.Bytes("commit", "-q", "-m", msg); err != nil {
		return m.undo(run, store, err)
	}
	return nil
}

// put stages a file and checks it out, line endings and all.
func put(r *gitx.Repo, name, mode, text string) error {
	hash, err := r.Input([]byte(text), "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	if _, err := r.Bytes("update-index", "--cacheinfo", mode+","+strings.TrimSpace(string(hash))+","+name); err != nil {
		return err
	}
	_, err = r.Bytes("checkout-index", "-f", "-q", "--", name)
	return err
}

func (m *Manager) unmerged() ([]string, error) {
	return m.repo.Z("diff", "--name-only", "--diff-filter=U", "-z")
}

// undo takes back a merge that did not work out and says why.
func (m *Manager) undo(run *Run, store *guard.Store, why error) error {
	left, _ := m.unmerged()
	if _, err := m.repo.Bytes("merge", "--abort"); err != nil {
		return why // git refused to start the merge
	}
	if len(left) == 0 {
		return fmt.Errorf("not merged, nothing was changed: %w", why)
	}
	return fmt.Errorf("merge conflict in %s, nothing was changed; merge %s by hand", store.Redact(strings.Join(left, ", ")), run.Branch)
}

// Conflict is something a run cannot be merged together with.
type Conflict struct {
	With  string   `json:"with,omitempty"` // another run, or empty for the current branch
	Files []string `json:"files"`
}

// verdict is the outcome of a merge that was only tried out.
type verdict struct {
	bad   bool
	files []string
}

// try merges two commits without touching the working tree. It needs git 2.38;
// older versions just give no warnings.
func (m *Manager) try(a, b string) verdict {
	out, err := m.repo.Bytes("merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b)
	var ge *gitx.Error
	var exit *exec.ExitError
	if !errors.As(err, &ge) || !errors.As(ge.Err, &exit) || exit.ExitCode() != 1 {
		return verdict{}
	}
	v := verdict{bad: true}
	for _, f := range strings.Split(string(out), "\x00")[1:] { // the first is the tree
		if f == "" {
			break
		}
		v.files = append(v.files, f)
	}
	return v
}

// without drops a file that styr sorts out by itself.
func (v verdict) without(name string) verdict {
	if i := slices.Index(v.files, name); i >= 0 {
		v.files = slices.Delete(slices.Clone(v.files), i, i+1)
		v.bad = len(v.files) > 0
	}
	return v
}

// Changed lists the files a finished run wants to change.
func (m *Manager) Changed(r Run) []string {
	if r.Branch == "" || r.Status == Running {
		return nil
	}
	z, _ := m.repo.Z("diff", "--name-only", "--no-renames", "--no-ext-diff", "-z", r.Base, r.Branch, "--")
	return z
}

// maxPairs is how many waiting runs are compared with each other.
const maxPairs = 10

// Check fills in Conflicts for the runs that wait for review: with the current
// branch, and otherwise with each other. Commits never change, so each pair is
// only tried once.
func (m *Manager) Check(runs []Run) {
	waiting := []*Run{}
	for i := range runs {
		if runs[i].Status == Review && runs[i].Branch != "" {
			waiting = append(waiting, &runs[i])
		}
	}
	if len(waiting) == 0 {
		return
	}
	head, err := m.repo.Line("rev-parse", "HEAD")
	if err != nil {
		return
	}
	refs, err := m.repo.Line("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/styr/")
	if err != nil {
		return
	}
	store, err := guard.Open(m.repo)
	if err != nil {
		return
	}
	tips := map[string]string{}
	for _, l := range strings.Split(refs, "\n") {
		name, tip, _ := strings.Cut(l, " ")
		tips[name] = tip
	}

	m.tryMu.Lock()
	defer m.tryMu.Unlock()
	tried, logs := map[string]verdict{}, map[string]string{} // only what is still in use
	try := func(a, b string) verdict {
		v, ok := m.tried[a+b]
		if !ok {
			v = m.try(a, b)
		}
		tried[a+b] = v
		return v
	}
	log := func(r *Run) string {
		tip := tips[r.Branch]
		name, ok := m.logs[tip]
		if !ok {
			name, _ = m.logged(r.Base, tip)
		}
		logs[tip] = name
		return name
	}
	report := func(r *Run, with string, v verdict) {
		c := Conflict{With: with, Files: []string{}}
		for _, f := range v.files {
			c.Files = append(c.Files, store.Redact(f))
		}
		r.Conflicts = append(r.Conflicts, c)
	}
	clean := []*Run{}
	for _, r := range waiting {
		if tips[r.Branch] == "" {
			continue
		}
		if v := try(head, tips[r.Branch]).without(log(r)); v.bad {
			report(r, "", v)
		} else if len(clean) < maxPairs {
			clean = append(clean, r)
		}
	}
	for i, a := range clean {
		for _, b := range clean[i+1:] {
			v := try(tips[a.Branch], tips[b.Branch])
			if log(a) == log(b) {
				v = v.without(log(a))
			}
			if v.bad {
				report(a, b.ID, v)
				report(b, a.ID, v)
			}
		}
	}
	m.tried, m.logs = tried, logs
}
