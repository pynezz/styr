// Package agent runs coding agents on isolated copies of the repository. Each
// run gets its own git worktree and branch, so nothing reaches the working
// tree until a person has looked at the diff and merged it.
package agent

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pynezz/styr/internal/box"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
)

// Options is what a person chose when starting a run.
type Options struct {
	Kind      string  `json:"kind"`
	Runner    string  `json:"runner"`
	Prompt    string  `json:"prompt"`
	TaskID    string  `json:"task_id,omitempty"`
	Model     string  `json:"model,omitempty"` // empty to go by Level
	Level     string  `json:"level,omitempty"` // empty to go by Kind
	Commands  bool    `json:"commands"`        // allow shell commands, in containers
	Network   bool    `json:"network"`         // and let those download things
	BudgetUSD float64 `json:"budget_usd,omitempty"`
}

// Run states.
const (
	Running = "running"
	Review  = "review"  // finished with changes waiting for a person
	Done    = "done"    // finished, nothing to merge
	Blocked = "blocked" // changes exist but the guard refused to commit them
	Failed  = "failed"
	Stopped = "stopped"
	Merged  = "merged"

	Testing  = "testing"  // on its way in, if the tests pass
	Replaced = "replaced" // somebody merged a redo of it
)

// Run is one agent job.
type Run struct {
	Options
	ID      string  `json:"id"`
	Status  string  `json:"status"`
	Note    string  `json:"note,omitempty"`
	Branch  string  `json:"branch,omitempty"`
	Base    string  `json:"base"`
	Started int64   `json:"started"`
	Ended   int64   `json:"ended,omitempty"`
	Result  string  `json:"result,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
	Plan    *Plan   `json:"plan,omitempty"`
	PID     int     `json:"pid,omitempty"` // the styr process that follows it

	Redoes string `json:"redoes,omitempty"` // the run this one puts on top of the current version
	Idea   string `json:"idea,omitempty"`   // the suggestion it was started for
	Shift  bool   `json:"shift,omitempty"`  // started by nobody, see Shift
	Used   string `json:"used,omitempty"`   // the model that did it

	Tested *TestResult `json:"tested,omitempty"` // unfinished while Ended is 0

	Conflicts []Conflict `json:"conflicts,omitempty"` // see Check, never saved
	clashes   []string   // files a redo has to sort out
	halted    string     // why a shift stopped it
}

// Manager owns the runs of one repository.
type Manager struct {
	repo      *gitx.Repo
	dir       string // <git common dir>/styr
	configDir string
	bin       string // this program, which agents start to run commands
	Max       int

	mu     sync.Mutex
	runs   map[string]*Run
	saved  map[string]time.Time // when each run.json was last written
	cancel map[string]func()    // runs this process follows
	closed bool                 // no new runs, see Close
	wg     sync.WaitGroup

	ideaMu sync.Mutex // one change to an idea at a time

	shiftMu sync.Mutex
	offDuty chan struct{} // closing it ends the shift, nil if there is none
	pace    pace

	meterMu sync.Mutex
	meters  map[string]*meter

	mergeMu sync.Mutex // one merge at a time

	tryMu sync.Mutex
	tried map[string]verdict // merges tried out, by the two commits
	logs  map[string]string  // the changelog each commit only added to
}

// NewManager loads earlier runs.
func NewManager(r *gitx.Repo) (*Manager, error) {
	common, err := r.CommonDir()
	if err != nil {
		return nil, err
	}
	bin, err := os.Executable()
	if err != nil {
		bin = "styr"
	}
	m := &Manager{repo: r, dir: filepath.Join(common, "styr"), configDir: guard.ConfigDir(), bin: bin, Max: 3,
		runs: map[string]*Run{}, saved: map[string]time.Time{}, cancel: map[string]func(){}}
	m.sync()
	return m, nil
}

// sync picks up runs that another styr on the same repository started, changed
// or discarded. The files are the record. Call it with mu held.
func (m *Manager) sync() {
	names, _ := filepath.Glob(filepath.Join(m.dir, "runs", "*", "run.json"))
	found := map[string]bool{}
	for _, n := range names {
		id := filepath.Base(filepath.Dir(n))
		st, err := os.Stat(n)
		if err != nil || !validID(id) {
			continue
		}
		found[id] = true
		if _, mine := m.cancel[id]; mine {
			continue
		}
		if r := m.runs[id]; r != nil && r.Status != Running && r.Status != Testing && m.saved[id].Equal(st.ModTime()) {
			continue
		}
		b, err := os.ReadFile(n)
		if err != nil {
			continue
		}
		var run Run
		if json.Unmarshal(b, &run) != nil || run.ID != id {
			continue
		}
		if run.Status == Running && (run.PID == os.Getpid() || !alive(run.PID)) {
			run.Status, run.Note = Stopped, "styr stopped while this run was active"
		}
		if run.Status == Testing && (run.PID == os.Getpid() || !alive(run.PID)) {
			run.Status, run.Note = Review, "styr stopped before the tests were done"
		}
		m.runs[id], m.saved[id] = &run, st.ModTime()
	}
	for id := range m.runs {
		if _, mine := m.cancel[id]; !mine && !found[id] {
			delete(m.runs, id)
			delete(m.saved, id)
		}
	}
}

// ConfigDir is where runner configuration is read from.
func (m *Manager) ConfigDir() string { return m.configDir }

func validID(id string) bool {
	if len(id) != 12 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (m *Manager) runDir(id string) string { return filepath.Join(m.dir, "runs", id) }

// worktree lives outside .git on purpose: agents treat everything under a .git
// directory as protected and could not edit files there.
func (m *Manager) worktree(id string) string {
	base := os.Getenv("STYR_CACHE_DIR")
	if base == "" {
		c, err := os.UserCacheDir()
		if err != nil {
			c = filepath.Join(m.configDir, "cache")
		}
		base = filepath.Join(c, "styr")
	}
	sum := sha256.Sum256([]byte(m.dir))
	return filepath.Join(base, "worktrees", hex.EncodeToString(sum[:6]), id)
}

func (m *Manager) persist(r *Run) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err == nil {
		err = gitx.WriteFile(filepath.Join(m.runDir(r.ID), "run.json"), b, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "styr: could not save run:", err)
	}
}

// List returns runs, newest first.
func (m *Manager) List() []Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	out := []Run{}
	for _, r := range m.runs {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Started != out[j].Started {
			return out[i].Started > out[j].Started
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// Get returns one run.
func (m *Manager) Get(id string) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	r, ok := m.runs[id]
	if !ok {
		return Run{}, errors.New("no such run")
	}
	return *r, nil
}

// Events returns a run's log from the given index.
func (m *Manager) Events(id string, from int) ([]Event, error) {
	out := []Event{}
	if !validID(id) {
		return out, errors.New("no such run")
	}
	f, err := os.Open(filepath.Join(m.runDir(id), "log.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for i := 0; sc.Scan(); i++ {
		var e Event
		if i >= from && json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Prompt assembles the full instruction sent to the agent.
func (m *Manager) Prompt(k Kind, o Options, extra string) string {
	var s strings.Builder
	s.WriteString(k.brief)
	s.WriteString("\n\nRead AGENTS.md first if it exists and follow it. Do not run git commands that commit, push or change branches: your changes are collected for review when you finish. Never copy secrets, credentials or personal data into files or your answer.\n")
	s.WriteString("\nNever install dependencies, packages or toolchains on this machine: no node_modules, no virtualenvs, nothing global. What the project needs lives in Podman containers, with installed dependencies in a volume. When you write down how to install, build or test something, write it that way too, unless AGENTS.md says otherwise.\n")
	switch {
	case o.Commands && o.Network:
		s.WriteString("\nRun commands with the " + box.Tool + " tool from the " + box.Server + " server. It starts a container for each one and can download dependencies.\n")
	case o.Commands:
		s.WriteString("\nRun commands with the " + box.Tool + " tool from the " + box.Server + " server. It starts a container for each one, without a network. If something has to be downloaded first, say so in your answer and do not work around it.\n")
	case k.Edits && !k.apply:
		s.WriteString("\nThis job came without a container to run things in. If something has to be installed, built or tested, say so in your answer.\n")
	}
	if extra != "" {
		s.WriteString("\n" + extra)
	}
	if o.Prompt != "" {
		s.WriteString("\n## Job\n\n" + o.Prompt + "\n")
	}
	return s.String()
}

// Start launches a run. extra is context gathered by the caller.
func (m *Manager) Start(o Options, extra string) (Run, error) {
	return m.start(o, extra, nil, origin{})
}

// origin is what a run was started for, other than a person asking.
type origin struct {
	idea  string
	shift bool
}

var (
	errBusy   = errors.New("there are enough agents at work")
	errClosed = errors.New("styr is stopping")
)

// start launches a run, on top of the work of an old one or for an idea if
// there is one.
func (m *Manager) start(o Options, extra string, old *Run, by origin) (Run, error) {
	k, ok := KindByID(o.Kind)
	if !ok {
		return Run{}, fmt.Errorf("unknown kind %q", o.Kind)
	}
	var rn *Runner
	for _, c := range Runners(m.configDir) {
		if c.ID == o.Runner {
			rn = &c
		}
	}
	if rn == nil || !rn.Available {
		return Run{}, fmt.Errorf("runner %q is not installed", o.Runner)
	}
	if o.Kind != "coordinator" && o.Kind != "security-audit" && o.Kind != "verify-docs" && o.Kind != SuggestOne && strings.TrimSpace(o.Prompt) == "" {
		return Run{}, errors.New("describe the job")
	}
	route, err := m.route(k, &o)
	if err != nil {
		return Run{}, err
	}
	// A custom runner brings its own way of running commands.
	o.Commands = (o.Commands || o.Network) && len(rn.Command) == 0
	o.Network = o.Network && o.Commands
	if o.Commands {
		if err := box.Ready(); err != nil {
			return Run{}, err
		}
	}
	if !m.repo.HasHead() {
		return Run{}, errors.New("make a first commit before starting agents")
	}
	base, err := m.repo.Line("rev-parse", "HEAD")
	if err != nil {
		return Run{}, err
	}
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return Run{}, err
	}
	id := hex.EncodeToString(raw)
	run := &Run{Options: o, ID: id, Status: Running, Base: base, Branch: "styr/" + id, Started: time.Now().Unix(), PID: os.Getpid(), Idea: by.idea, Shift: by.shift, Used: route.Model}
	if old != nil {
		run.Redoes, k.brief = old.ID, redoBrief
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Run{}, errClosed
	}
	active, own := 0, 0
	for id := range m.cancel {
		if r := m.runs[id]; r.Status == Running {
			active++
			if !r.Shift {
				own++
			}
		}
	}
	if by.shift && active >= m.Max {
		return Run{}, errBusy
	}
	if own >= m.Max { // a shift never keeps a person waiting
		return Run{}, fmt.Errorf("%d runs are already active", m.Max)
	}
	wt := m.worktree(id)
	if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
		return Run{}, err
	}
	// Repository hooks are disabled for the checkout.
	if _, err := m.repo.Bytes("-c", "core.hooksPath="+os.DevNull, "worktree", "add", "-q", "-b", run.Branch, wt, base); err != nil {
		return Run{}, err
	}
	link, err := os.ReadFile(filepath.Join(wt, ".git"))
	if err != nil {
		return Run{}, err
	}
	boxed := []string{m.bin, "box"}
	if o.Network {
		boxed = append(boxed, "-network")
	}
	// The last one is the main checkout, if styr was started in another one.
	trees := []string{wt, m.repo.Dir, filepath.Dir(filepath.Dir(m.dir))}
	cmd, err := command(*rn, k, o, route, append(boxed, id, wt), trees)
	if err == nil && old != nil {
		var clashes string
		clashes, err = m.carry(run, old)
		extra = clashes + "\n" + extra
	}
	kept := box.Installed(wt) // some projects commit their dependencies
	if err == nil {
		err = os.MkdirAll(m.runDir(id), 0o700)
	}
	var log *os.File
	if err == nil {
		log, err = os.OpenFile(filepath.Join(m.runDir(id), "log.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	undo := func() {}
	if err == nil && by.idea != "" {
		undo, err = m.attach(by.idea, run)
	}
	if takes := k.Edits && !k.apply && old == nil; err == nil && (takes || k.ID == "coordinator") {
		extra += m.notes(run, takes)
	}
	var out io.ReadCloser
	if err == nil {
		cmd.Dir = wt
		cmd.Stdin = strings.NewReader(m.Prompt(k, o, extra))
		group(cmd)
		out, err = cmd.StdoutPipe()
		cmd.Stderr = cmd.Stdout
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		if log != nil {
			log.Close()
		}
		undo()
		m.release(run)
		m.remove(run)
		return Run{}, err
	}
	stopped := false
	m.cancel[id] = func() { stopped = true; kill(cmd) }
	m.runs[id] = run
	m.persist(run)
	m.wg.Add(1)
	go m.follow(run, old, k, cmd, out, log, link, kept, &stopped)
	return *run, nil
}

func (m *Manager) follow(run, old *Run, k Kind, cmd *exec.Cmd, out io.ReadCloser, log *os.File, link []byte, kept map[string]bool, stopped *bool) {
	defer m.wg.Done()
	defer log.Close()
	res := outcome{}
	enc := json.NewEncoder(log)
	store, serr := guard.Open(m.repo)
	write := func(e Event) {
		e.Time = time.Now().Unix()
		if serr == nil {
			e.Text = store.Redact(e.Text)
		}
		_ = enc.Encode(e)
	}
	br := bufio.NewReaderSize(out, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			for _, e := range decode(run.Runner, bytes.TrimRight(line, "\n"), &res) {
				write(e)
			}
		}
		if err != nil {
			break
		}
	}
	werr := cmd.Wait()
	var berr error
	if run.Commands {
		berr = box.Clean(run.ID)
	}

	m.mu.Lock()
	wasStopped, halted := *stopped, run.halted
	m.mu.Unlock()

	status, note := Done, ""
	changed, cerr := false, error(nil)
	if berr != nil {
		// A container that is still there could change files under git's feet.
		cerr = fmt.Errorf("could not remove the run's containers, so its changes were not collected: %w", berr)
	} else {
		changed, cerr = m.collect(run, k, link, kept)
	}
	switch {
	case wasStopped && halted != "":
		if status, note = Stopped, halted; changed {
			status = Review
		}
	case wasStopped:
		status, note = Stopped, "stopped by you"
	case werr != nil || res.failed:
		status = Failed
		if werr != nil {
			note = werr.Error()
		}
	case changed:
		status = Review
		if left := m.unsettled(run, old); len(left) > 0 {
			status, note = Failed, "it left conflict markers in "+strings.Join(left, ", ")
			if serr == nil {
				note = store.Redact(note)
			}
		}
	}
	if cerr != nil {
		note = cerr.Error()
		if errors.Is(cerr, errBlocked) {
			status = Blocked
		} else {
			status = Failed
		}
	}
	if status == Review && k.apply {
		if ok, err := m.paperwork(run); err != nil || !ok {
			note = "it changed more than the project files, so have a look first"
		} else if err := m.merge(run, ""); err != nil {
			note = err.Error()
		} else {
			status = Merged
		}
	}
	if serr != nil {
		store = nil
	}
	next := m.settle(run, status, note, &res, store)
	if k.ID == "coordinator" && res.plan == nil {
		res.plan = res.jobs()
	}
	if p := res.plan; p != nil && store != nil {
		p.Summary = store.Redact(p.Summary)
		for i, j := range p.Jobs {
			p.Jobs[i].Title, p.Jobs[i].Prompt, p.Jobs[i].Why = store.Redact(j.Title), store.Redact(j.Prompt), store.Redact(j.Why)
			for n, f := range j.Files {
				j.Files[n] = store.Redact(f)
			}
		}
	}
	if serr == nil {
		res.result = store.Redact(res.result)
	}
	write(Event{Type: "status", Text: strings.TrimSpace(status + " " + note)})

	m.finish(run, status, note, res)
	if next { // only now, because this run took up a place too
		m.stuck(run.Idea, m.carryOut(run.Idea))
	}
}

func (m *Manager) finish(run *Run, status, note string, res outcome) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run.Status, run.Note, run.Result, run.CostUSD, run.Plan = status, note, res.result, res.cost, res.plan
	run.Ended = time.Now().Unix()
	delete(m.cancel, run.ID)
	if status == Merged {
		m.remove(run)
	}
	m.persist(run)
}

// paperwork reports whether a run only wrote the Markdown files that describe
// the project. Anything else, including links and deletions, needs a person.
func (m *Manager) paperwork(run *Run) (bool, error) {
	z, err := m.repo.Z("diff", "--raw", "-z", "--no-renames", "--no-ext-diff", run.Base, run.Branch, "--")
	if err != nil {
		return false, err
	}
	dir := project.BacklogDir(m.repo) + "/tasks/"
	for i := 0; i+1 < len(z); i += 2 {
		f := strings.Fields(z[i]) // :oldmode newmode oldhash newhash status
		if len(f) != 5 || f[1] != "100644" || (f[4] != "A" && f[4] != "M") {
			return false, nil
		}
		p := z[i+1]
		switch p {
		case "README.md", "AGENTS.md", "PLAN.md", "CHANGELOG.md", "SECURITY.md":
			continue
		}
		name, ok := strings.CutPrefix(p, dir)
		if !ok || strings.Contains(name, "/") || !strings.HasSuffix(name, ".md") {
			return false, nil
		}
	}
	return len(z) > 0, nil
}

var errBlocked = errors.New("the guard found private terms in the changes, nothing was committed")

func (m *Manager) tree(run *Run) *gitx.Repo { return &gitx.Repo{Dir: m.worktree(run.ID)} }

// collect commits whatever the agent changed onto its branch.
func (m *Manager) collect(run *Run, k Kind, link []byte, kept map[string]bool) (bool, error) {
	wt := m.tree(run)
	// An agent that rewrote the worktree's .git file could point git at a
	// config it controls, which git would then execute. Refuse to go on.
	now, err := os.ReadFile(filepath.Join(wt.Dir, ".git"))
	if err != nil || !bytes.Equal(now, link) {
		return false, errors.New("the worktree's .git file was changed during the run; inspect it by hand, styr will not run git there")
	}
	// Whatever an agent installed here anyway does not stay, or get committed.
	if _, err := box.Sweep(wt.Dir, kept); err != nil {
		return false, err
	}
	head, err := wt.Line("rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	dirty, err := wt.Line("status", "--porcelain")
	if err != nil {
		return false, err
	}
	if dirty == "" && head == run.Base {
		return false, nil
	}
	if dirty != "" {
		if _, err := wt.Bytes("add", "-A"); err != nil {
			return true, err
		}
		store, err := guard.Open(wt)
		if err != nil {
			return true, err
		}
		found, err := store.Staged()
		if err != nil {
			return true, err
		}
		if len(found) > 0 {
			return true, errBlocked
		}
		title := strings.TrimSpace(strings.SplitN(run.Prompt+"\n", "\n", 2)[0])
		if title == "" {
			title = k.Name
		}
		title = store.Redact(clip(title, 60))
		// Hooks are off: a hooks directory inside the tree could have been
		// edited by the agent. The guard has just run in this process.
		if _, err := wt.Bytes("-c", "core.hooksPath="+os.DevNull, "commit", "-q", "-m", "styr: "+title, "-m", "Agent run "+run.ID+" ("+run.Runner+", "+k.ID+")"); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Stop ends an active run.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.cancel[id]
	if !ok {
		m.sync()
		if r := m.runs[id]; r != nil && (r.Status == Running || r.Status == Testing) {
			return errors.New("another styr is running that one, stop it there")
		}
		return errors.New("that run is not active")
	}
	c()
	return nil
}

// Diff is what the run would add to the current branch.
func (m *Manager) Diff(id string) (string, error) {
	run, err := m.Get(id)
	if err != nil {
		return "", err
	}
	store, err := guard.Open(m.repo)
	if err != nil {
		return "", err
	}
	args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", run.Base}
	switch {
	case run.Status == Blocked:
		b, err := m.tree(&run).Bytes(append(args[:4:4], "--cached", run.Base)...)
		return store.Redact(clip(string(b), 400_000)), err
	case run.Branch == "":
		return "", nil
	}
	b, err := m.repo.Bytes(append(args, run.Branch, "--")...)
	if err != nil {
		return "", nil // branch already removed
	}
	return store.Redact(clip(string(b), 400_000)), nil
}

// Merge brings a reviewed run into the current branch. If there are tests, it
// only starts those, and the run goes in by itself once they pass.
func (m *Manager) Merge(id string) error {
	recipe, err := m.Recipe()
	if err != nil {
		return err
	}
	if recipe == nil {
		return m.MergeUntested(id)
	}
	run, err := m.reviewed(id)
	if err != nil {
		return err
	}
	return m.test(run, *recipe)
}

// MergeUntested brings a reviewed run into the current branch right away.
func (m *Manager) MergeUntested(id string) error {
	run, err := m.reviewed(id)
	if err != nil {
		return err
	}
	return m.land(&run, "")
}

func (m *Manager) reviewed(id string) (Run, error) {
	run, err := m.Get(id)
	if err == nil && run.Status != Review {
		err = errors.New("only a run waiting for review can be merged")
	}
	return run, err
}

// Files gives access to what an active run has written so far. Only read files
// through it: running git in a tree an agent is working in is not safe.
func (m *Manager) Files(id string) (*gitx.Repo, bool) {
	run, err := m.Get(id)
	if err != nil || run.Status != Running {
		return nil, false
	}
	return m.tree(&run), true
}

// Discard throws a run away, including its branch and log.
func (m *Manager) Discard(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	r, ok := m.runs[id]
	if !ok {
		return errors.New("no such run")
	}
	if r.Status == Running || r.Status == Testing {
		return errors.New("stop the run first")
	}
	if r.Commands || r.Tested != nil {
		// Normally gone already, unless styr was killed during the run.
		_ = box.Clean(id)
	}
	if r.Status != Merged && r.Status != Replaced && r.Status != Done {
		m.release(r)
	}
	if r.Status == Review && !r.fails() && !strings.HasPrefix(r.Note, "stopped") { // half done says nothing
		m.keepScore(r, thrownOut)
	}
	m.remove(r)
	delete(m.runs, id)
	return os.RemoveAll(m.runDir(id))
}

func (m *Manager) remove(r *Run) {
	m.removeTestTree(r.ID)
	_, _ = m.repo.Bytes("worktree", "remove", "--force", m.worktree(r.ID))
	_ = os.RemoveAll(m.worktree(r.ID))
	_, _ = m.repo.Bytes("worktree", "prune")
	if r.Branch != "" {
		_, _ = m.repo.Bytes("branch", "-q", "-D", r.Branch)
		r.Branch = ""
	}
}

// Close stops every active run and waits for them to be saved.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	_ = m.StopShift()
	m.mu.Lock()
	for id, c := range m.cancel {
		if r := m.runs[id]; r.Shift && r.halted == "" {
			r.halted = "stopped because styr was closed, so this may not be finished"
		}
		c()
	}
	m.mu.Unlock()
	m.wg.Wait()
}

// Wait blocks until all runs have finished.
func (m *Manager) Wait() { m.wg.Wait() }
