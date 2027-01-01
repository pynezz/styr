package agent

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
)

// redoBrief is used instead of the brief of the job itself.
const redoBrief = `The job below is already done, but the project moved on in the meantime. The finished work has now been put on top of the current version, and most of it fits. Your job is to sort out the part that does not, described below, and not to do the work again.

When that is settled, read through the rest of the work: it was put in place without anybody checking that it still agrees with the current code, such as renamed functions and changed arguments. Fix what no longer fits and leave everything else alone. CHANGELOG.md is taken care of.

Finish with a few sentences on what was wrong and how you settled it.`

const clashGuide = `## What clashes

A clash inside a file looks like this:

<<<<<<< HEAD
the project as it is now
||||||| (a commit)
how it was before either side changed it
=======
what the job made of it
>>>>>>> (a branch)

Compare each side with the middle to see what it was trying to do, and write the version that does both. Do not just pick a side. If both cannot be had, keep the project as it is now and say so in your answer. Where one side deleted a file the other one changed, decide whether the file is still needed. Remove every marker.

`

const failGuide = `## What fails

The tests did not pass with this work on top of the project. Find the cause and fix that. Do not remove, skip or loosen a test to get it through, unless the job itself changed what the test should expect. If you did, say so.

`

// fails reports whether the last word on a run is that its tests do not pass.
func (r *Run) fails() bool { return r.Tested != nil && r.Tested.Ended > 0 && !r.Tested.OK }

// Redo starts a new run that puts the work of an earlier one on top of the
// current version. The earlier one stays as it is until the new one is merged.
func (m *Manager) Redo(id, extra string) (Run, error) {
	old, err := m.Get(id)
	if err != nil {
		return Run{}, err
	}
	if old.Status != Review {
		return Run{}, errors.New("only a run waiting for review can be redone")
	}
	for _, r := range m.List() {
		if r.Redoes == id && (r.Status == Running || r.Status == Review || r.Status == Testing) {
			return Run{}, errors.New("somebody is on it already, see run " + r.ID)
		}
	}
	o := old.Options
	if k, _ := KindByID(o.Kind); k.apply {
		o.Kind = "task" // setup merges by itself, this should not
	}
	if k, _ := KindByID(o.Kind); !k.Edits {
		return Run{}, errors.New("that kind of job may not change files, so it cannot be redone")
	}
	if old.fails() && known(o.Level) != "" {
		o.Level = harder(o.Level) // it was too much for that one
	}
	return m.start(o, extra, &old, origin{})
}

func endMarker(old *Run) string { return ">>>>>>> " + old.Branch }

// carry puts the work of an earlier run into the worktree of a new one, before
// any agent has been in there. It returns what the agent needs to know.
func (m *Manager) carry(run, old *Run) (string, error) {
	store, err := guard.Open(m.repo)
	if err != nil {
		return "", err
	}
	wt := m.tree(run)
	out, name, err := m.overlay(wt, run.Base, old.Branch)
	if err != nil {
		return "", err
	}
	z, err := wt.Z("ls-files", "-u", "-z")
	if err != nil {
		return "", err
	}
	sides := map[string]string{}
	for _, e := range z { // mode hash side<tab>path
		meta, path, _ := strings.Cut(e, "\t")
		sides[path] += meta[len(meta)-1:]
	}
	if len(sides) == 0 && !old.fails() {
		return "", errors.New("it fits as it is, so just merge it")
	}
	for path, s := range sides {
		// Git keeps the current version of what it cannot merge line by line,
		// such as images. The agent would never know there was another.
		if strings.Contains(s, "2") && strings.Contains(s, "3") && !contains(wt, path, endMarker(old)) {
			return "", fmt.Errorf("%s clashes and is not text, so merge %s by hand", store.Redact(path), old.Branch)
		}
		run.clashes = append(run.clashes, path)
	}
	slices.Sort(run.clashes)
	var s strings.Builder
	if len(sides) > 0 {
		s.WriteString(clashGuide)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "CONFLICT") && (name == "" || !strings.HasSuffix(l, " "+name)) {
			s.WriteString("- " + l + "\n")
		}
	}
	if t := old.Tested; old.fails() {
		text := t.Text
		if over := len(text) - 12_000; over > 0 {
			text = "…" + strings.ToValidUTF8(text[over:], "")
		}
		fmt.Fprintf(&s, "\n%sThis is what was run, in a container from %s:\n\n%s\n\nAnd this is how it ended:\n\n````\n%s\n````\n", failGuide, t.Image, t.Command, text)
	}
	return store.Redact(s.String()), nil
}

func contains(r *gitx.Repo, path, text string) bool {
	full, err := r.SafePath(path)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(full)
	return err == nil && strings.Contains(string(b), text)
}

// unsettled lists the files where a redo left conflict markers behind.
func (m *Manager) unsettled(run, old *Run) []string {
	if len(run.clashes) == 0 {
		return nil
	}
	args := []string{"--literal-pathspecs", "grep", "-z", "-l", "-G", "-e", "^<<<<<<< HEAD", "-e", "^||||||| ", "-e", "^" + endMarker(old), run.Branch, "--"}
	z, _ := m.repo.Z(append(args, run.clashes...)...) // it fails when there is nothing to find
	for i := range z {
		z[i] = strings.TrimPrefix(z[i], run.Branch+":")
	}
	return z
}

// replace tidies away the runs that a merged one was a redo of. Call it with mu
// held.
func (m *Manager) replace(r *Run) {
	for o := m.runs[r.Redoes]; o != nil && o.Status == Review; o = m.runs[o.Redoes] {
		o.Status, o.Note = Replaced, "redone by "+r.ID
		m.remove(o)
		m.persist(o)
	}
}
