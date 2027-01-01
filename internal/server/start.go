package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
)

// NewWaiting serves a folder that is not a repository yet. Nothing is written
// until someone starts a project from the page.
func NewWaiting(dir, token, version, bin string) *Server {
	s := &Server{Token: token, Version: version, Bin: bin, dir: dir}
	s.waiting.Store(true)
	return s
}

// Close stops the agents, after any request that is still changing something.
func (s *Server) Close() {
	s.writes.Lock()
	defer s.writes.Unlock()
	if s.Agents != nil {
		s.Agents.Close()
	}
}

func (s *Server) open(r *gitx.Repo) error {
	store, err := guard.Open(r)
	if err != nil {
		return err
	}
	agents, err := agent.NewManager(r)
	if err != nil {
		return err
	}
	s.Repo, s.Store, s.Agents = r, store, agents
	s.waiting.Store(false) // publishes the fields above to other requests
	return nil
}

// shared reports whether dir is a place that holds projects rather than being
// one: the home folder, the root, or a folder with repositories in it.
func shared(dir string) bool {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	dir = real(dir)
	if home, err := os.UserHomeDir(); err == nil && dir == real(home) {
		return true
	}
	if dir == filepath.Dir(dir) {
		return true
	}
	repos, _ := filepath.Glob(filepath.Join(escapeGlob(dir), "*", ".git"))
	return len(repos) > 0
}

// tilde shortens a path in the home folder for display.
func tilde(p string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if rel, err := filepath.Rel(home, p); err == nil && filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	return p
}

func escapeGlob(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

func (s *Server) waitingState() State {
	st := State{Name: filepath.Base(s.dir), Path: tilde(s.dir), Version: s.Version, Fresh: true, Waiting: true, Subfolder: shared(s.dir),
		Dirty: []string{}, Docs: []project.Doc{}, Releases: []project.Release{}, Commits: []project.Commit{}, Activity: []int{}, Missing: []string{},
		Board:   project.Board{Statuses: []string{}, Tasks: []project.Task{}},
		Hooks:   guard.HookStatus{Installed: []string{}, Missing: []string{}},
		Runs:    []agent.Run{},
		Runners: agent.Runners(guard.ConfigDir()), Kinds: agent.Kinds,
		Questions: []project.Question{}, Ideas: []agent.Idea{}, Metered: []string{}}
	if st.Subfolder {
		st.Name = ""
	}
	return st
}

// create makes the repository a waiting server has been waiting for.
func (s *Server) create(name string) error {
	dir := s.dir
	if shared(dir) {
		dir = filepath.Join(dir, project.FolderName(name))
		if in, err := os.ReadDir(dir); err == nil && len(in) > 0 {
			return fmt.Errorf("%s already exists; pick another name, or run styr in there", dir)
		}
	}
	r, err := gitx.Create(dir)
	if err != nil {
		return err
	}
	fmt.Println("Your project lives in", r.Dir)
	return s.open(r)
}

// commit records files styr wrote, and nothing else that happens to be staged.
func (s *Server) commit(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if _, err := s.Repo.Bytes(append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	found, err := s.Store.Staged()
	if err != nil {
		return err
	}
	for _, f := range found {
		for _, p := range paths {
			if f.Path == p {
				_, _ = s.Repo.Bytes(append([]string{"reset", "-q", "--"}, paths...)...)
				return fmt.Errorf("%s contains a private term (%s), so nothing was committed; the Guard page can help", p, f.Label)
			}
		}
	}
	// Hooks are off because the guard has just run in this process.
	_, err = s.Repo.Bytes(append([]string{"-c", "core.hooksPath=" + os.DevNull, "commit", "-q", "-m", "Start the project with styr", "--"}, paths...)...)
	if err != nil && (strings.Contains(err.Error(), "tell me who you are") || strings.Contains(err.Error(), "user.name") || strings.Contains(err.Error(), "ident name")) {
		return errors.New(`git does not know who you are yet, so nothing was committed. Run: git config --global user.name "Your name" and git config --global user.email you@example.com, then set up the project again`)
	}
	if err != nil && (strings.Contains(err.Error(), "failed to sign") || strings.Contains(err.Error(), "signing failed")) {
		return errors.New("git signs your commits, but it could not reach your key, so nothing was committed. Unlock the key (any signed commit in a terminal does it), then set up the project again")
	}
	return err
}

type started struct {
	Note string `json:"note,omitempty"` // something the person should know
	Run  string `json:"run,omitempty"`
}

func (s *Server) start(name, purpose, runner string) (started, error) {
	name, err := project.CleanName(name)
	if err != nil {
		return started{}, err
	}
	if len(purpose) > 4000 {
		return started{}, errors.New("that is more of a novel than a purpose, keep it under 4000 characters")
	}
	if s.waiting.Load() {
		if err := s.create(name); err != nil {
			return started{}, err
		}
	}
	paths, err := project.Start(s.Repo, name, purpose)
	if err != nil {
		return started{}, err
	}
	// From here on the project exists, so problems are notes and not failures.
	notes := []string{}
	if err := s.Store.Install(s.Bin); err != nil {
		notes = append(notes, "The commit guard is not installed: "+err.Error())
	}
	if err := s.commit(paths); err != nil {
		return started{Note: strings.Join(append(notes, err.Error()), " ")}, nil
	}
	out := started{}
	if runner != "" {
		o := agent.Options{Kind: agent.Setup, Runner: runner, Prompt: "Set up " + name}
		if p := strings.TrimSpace(purpose); p != "" {
			o.Prompt += "\n\nWhat it is about: " + p
		} else {
			o.Prompt += "\n\nThe person did not say what it is about. Work it out from the name and the files, and say so under open questions."
		}
		extra, err := s.context(o)
		if err == nil {
			var run agent.Run
			run, err = s.Agents.Start(o, s.Store.Redact(extra))
			out.Run = run.ID
		}
		if err != nil {
			notes = append(notes, "The agent did not start: "+err.Error())
		}
	}
	out.Note = strings.Join(notes, " ")
	return out, nil
}

// preview is what a setup run has written so far.
type preview struct {
	Tasks []previewTask `json:"tasks"`
	Docs  []string      `json:"docs"` // changed since the run started
}

type previewTask struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
	Checks   int    `json:"checks"`
}

func (s *Server) preview(id string) preview {
	p := preview{Tasks: []previewTask{}, Docs: []string{}}
	tree, ok := s.Agents.Files(id)
	if !ok {
		return p
	}
	board, err := project.ReadBoard(tree)
	if err != nil {
		return p // the run just finished and its files are gone
	}
	old, err := project.ReadBoard(s.Repo)
	if err != nil {
		return p
	}
	for _, t := range board.Tasks {
		if _, known := old.Find(t.ID); !known && len(p.Tasks) < 50 {
			p.Tasks = append(p.Tasks, previewTask{s.Store.Redact(t.ID), s.Store.Redact(t.Title), s.Store.Redact(t.Priority), len(t.Checks)})
		}
	}
	for _, f := range []string{"PLAN.md", "AGENTS.md", "README.md"} {
		if project.Differs(tree, s.Repo, f) {
			p.Docs = append(p.Docs, f)
		}
	}
	return p
}

func (s *Server) startRoutes(get, write func(string, handler)) {
	write("POST /api/start", func(r *http.Request) (any, error) {
		in, err := body[struct {
			Name    string `json:"name"`
			Purpose string `json:"purpose"`
			Runner  string `json:"runner"` // empty for no agent
		}](r)
		if err != nil {
			return nil, err
		}
		return s.start(in.Name, in.Purpose, in.Runner)
	})
	get("/api/runs/{id}/preview", func(r *http.Request) (any, error) { return s.preview(r.PathValue("id")), nil })
}
