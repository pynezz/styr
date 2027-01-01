package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/box"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
)

// Recipe says how to test the project. It lives in .git, where neither a
// branch nor an agent can change it.
type Recipe struct {
	Image   string `json:"image"`
	Command string `json:"command"`
	Network bool   `json:"network"` // may download things
}

// TestResult is what came out of testing a run together with the current
// branch. It is replaced as a whole, never changed.
type TestResult struct {
	Recipe
	Head    string `json:"head"` // the commit it was put on top of
	OK      bool   `json:"ok"`
	Text    string `json:"text,omitempty"`
	Started int64  `json:"started"`
	Ended   int64  `json:"ended,omitempty"`
}

func (m *Manager) recipeFile() string { return filepath.Join(m.dir, "tests.json") }

// Recipe returns how to test before merging, or nil if nobody asked for that.
func (m *Manager) Recipe() (*Recipe, error) {
	b, err := os.ReadFile(m.recipeFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Recipe
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s cannot be read, set up the tests again: %w", m.recipeFile(), err)
	}
	return &r, nil
}

// SetRecipe changes how to test. An empty command turns testing off.
func (m *Manager) SetRecipe(r Recipe) error {
	r.Image, r.Command = strings.TrimSpace(r.Image), strings.TrimSpace(r.Command)
	if r.Command == "" {
		if err := os.Remove(m.recipeFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if !box.IsImage(r.Image) {
		return fmt.Errorf("%q is not an image name, use something like docker.io/library/node:24", r.Image)
	}
	if err := box.Ready(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return gitx.WriteFile(m.recipeFile(), b, 0o600)
}

// overlay puts a branch on top of what is checked out in a worktree nobody else
// has been in, without committing. The changelog is taken care of. It returns
// git's own account, and the changelog's name if the branch added to it.
func (m *Manager) overlay(wt *gitx.Repo, head, branch string) (out, log string, err error) {
	base, err := wt.Line("merge-base", head, branch)
	if err != nil {
		return "", "", err
	}
	b, merr := wt.Bytes("-c", "core.hooksPath="+os.DevNull, "-c", "merge.conflictStyle=diff3", "-c", "rerere.enabled=false", "merge", "--squash", branch)
	if merr != nil {
		// A clash is an answer. Anything else means there was no merge.
		if z, err := wt.Z("ls-files", "-u", "-z"); err != nil || len(z) == 0 {
			return "", "", merr
		}
	}
	name, entries := m.logged(base, branch)
	if name != "" {
		if ours, mode, ok := m.file(head, name); ok {
			if err := put(wt, name, mode, project.AddEntries(ours, entries)); err != nil {
				return "", "", err
			}
		}
	}
	return string(b), name, nil
}

func (m *Manager) testTree(id string) string { return m.worktree(id) + "-test" }

func (m *Manager) removeTestTree(id string) {
	dir := m.testTree(id)
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	_, _ = m.repo.Bytes("worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	_, _ = m.repo.Bytes("worktree", "prune")
}

// test tries a run out on top of the current branch, and merges it if the
// tests pass. It returns once the tests have started.
func (m *Manager) test(run Run, recipe Recipe) error {
	if err := box.Ready(); err != nil {
		return err
	}
	store, err := m.mergeable(&run)
	if err != nil {
		return err
	}
	head, err := m.repo.Line("rev-parse", "HEAD")
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	r, ok := m.runs[run.ID]
	if !ok || r.Status != Review {
		return errors.New("only a run waiting for review can be merged")
	}
	for _, o := range m.runs {
		if o.Status == Testing {
			return errors.New("another run is being tested right now, one at a time")
		}
	}
	// Left over if styr was killed in the middle of this before.
	m.removeTestTree(run.ID)
	if err := box.Clean(run.ID); err != nil {
		return err
	}
	wt := &gitx.Repo{Dir: m.testTree(run.ID)}
	if err := os.MkdirAll(filepath.Dir(wt.Dir), 0o700); err != nil {
		return err
	}
	if _, err := m.repo.Bytes("-c", "core.hooksPath="+os.DevNull, "worktree", "add", "-q", "--detach", wt.Dir, head); err != nil {
		return err
	}
	_, _, err = m.overlay(wt, head, run.Branch)
	if err == nil {
		var left []string
		if left, err = wt.Z("diff", "--name-only", "--diff-filter=U", "-z"); err == nil && len(left) > 0 {
			err = fmt.Errorf("it conflicts in %s", store.Redact(strings.Join(left, ", ")))
		}
	}
	var b *box.Box
	if err == nil {
		b, err = box.New(run.ID, wt.Dir, recipe.Network)
	}
	if err != nil {
		m.removeTestTree(run.ID)
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel[run.ID] = cancel
	r.Status, r.Note, r.PID = Testing, "", os.Getpid()
	r.Tested = &TestResult{Recipe: recipe, Head: head, Started: time.Now().Unix()}
	m.persist(r)
	m.wg.Add(1)
	go m.finishTest(ctx, cancel, *r, b, store)
	return nil
}

func (m *Manager) finishTest(ctx context.Context, cancel func(), run Run, b *box.Box, store *guard.Store) {
	defer m.wg.Done()
	defer cancel()
	res := *run.Tested
	res.Text, res.OK = b.Test(ctx, res.Image, res.Command)
	res.Text, res.Ended = store.Redact(res.Text), time.Now().Unix()
	stopped := ctx.Err() != nil
	note := ""
	if err := box.Clean(run.ID); err != nil {
		note = "could not remove the containers of the tests: " + err.Error()
	}
	m.removeTestTree(run.ID)

	m.mu.Lock()
	r := m.runs[run.ID]
	r.Tested = &res
	if stopped {
		r.Tested, note = nil, "the tests were stopped"
	}
	m.mu.Unlock()
	if res.OK && !stopped {
		err := m.land(&run, res.Head)
		if err == nil {
			return
		}
		note = err.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cancel, run.ID)
	r.Status, r.Note = Review, note
	m.persist(r)
	if r.fails() {
		m.keepScore(r, wentWrong)
	}
}

// land merges a run and tidies up after it. If head is given, the branch must
// still be there: that is what was tested.
func (m *Manager) land(run *Run, head string) error {
	if err := m.merge(run, head); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cancel, run.ID)
	r, ok := m.runs[run.ID]
	if !ok {
		return nil // merged, and another styr has tidied it away already
	}
	r.Status, r.Note = Merged, ""
	m.remove(r)
	m.persist(r)
	m.keepScore(r, wentIn)
	m.replace(r)
	return nil
}

var goRe = regexp.MustCompile(`(?m)^go (\d+\.\d+)`)

// Suggest guesses how a project is tested, as a start for a person to correct.
func Suggest(r *gitx.Repo, files []string) Recipe {
	has := func(name string) bool { return slices.Contains(files, name) }
	read := func(name string) []byte {
		full, err := r.SafePath(name)
		if err != nil {
			return nil
		}
		if st, err := os.Stat(full); err != nil || st.Size() > 1<<20 {
			return nil
		}
		b, _ := os.ReadFile(full)
		return b
	}
	const hub = "docker.io/library/"
	switch {
	case has("go.mod"):
		tag := "1"
		if v := goRe.FindSubmatch(read("go.mod")); v != nil {
			tag = string(v[1])
		}
		return Recipe{hub + "golang:" + tag, "go test ./...", has("go.sum")}
	case has("package.json"):
		var p struct {
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal(read("package.json"), &p)
		if p.Scripts["test"] == "" {
			return Recipe{}
		}
		install := "npm install && npm test"
		if has("pnpm-lock.yaml") {
			install = "corepack enable && pnpm install --frozen-lockfile && pnpm test"
		} else if has("package-lock.json") {
			install = "npm ci && npm test"
		}
		return Recipe{hub + "node:24", install, true}
	case has("Cargo.toml"):
		return Recipe{hub + "rust:1", "cargo test", true}
	case has("requirements.txt"):
		return Recipe{hub + "python:3.13", "python -m venv .venv && .venv/bin/pip install -q pytest -r requirements.txt && .venv/bin/pytest", true}
	case has("pyproject.toml"):
		return Recipe{hub + "python:3.13", "python -m venv .venv && .venv/bin/pip install -q pytest -e . && .venv/bin/pytest", true}
	}
	return Recipe{}
}
