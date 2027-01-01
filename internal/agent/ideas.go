package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
)

// Idea is a suggestion for the project. A person's is checked by an agent and
// then acted on. An agent's waits for a person to say yes. They live in .git,
// like the runs.
type Idea struct {
	Means
	ID      string `json:"id"`
	By      string `json:"by"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Text    string `json:"text"`
	Why     string `json:"why,omitempty"`   // what the agent that checked it thinks
	Needs   string `json:"needs,omitempty"` // empty until an agent has said so
	Job     string `json:"job,omitempty"`   // what the next agent is told
	Level   string `json:"level,omitempty"` // how hard that is
	Run     string `json:"run,omitempty"`   // the one that works on it, or took it along
	Note    string `json:"note,omitempty"`  // why it is not getting anywhere
	Created int64  `json:"created"`
}

// Means is what the runs for an idea may use.
type Means struct {
	Runner   string `json:"runner"`
	Model    string `json:"model,omitempty"`
	Commands bool   `json:"commands"`
	Network  bool   `json:"network"`
}

func (w Means) or(was Means) Means {
	if w.Runner == "" {
		return was
	}
	return w
}

// Who an idea comes from.
const (
	Person = "person"
	Agent  = "agent"
)

// Idea states.
const (
	Thinking = "thinking" // an agent is checking it, or coming up with it
	Open     = "open"     // a person has to decide
	Awaiting = "awaiting" // a person decided to decide later
	Noted    = "noted"    // goes into the next run, or went into Run
	Doing    = "doing"    // Run carries it out
	Refused  = "refused"
)

// What an idea takes.
const (
	NeedsChange  = "change"
	NeedsContext = "context"
)

// maxIdea is the longest suggestion, in bytes.
const maxIdea = 8000

// finding is how an agent answers about an idea.
type finding struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Needs string `json:"needs"`
	Level string `json:"level"`
	Job   string `json:"job"`
}

func (f finding) ok() bool {
	return strings.TrimSpace(f.Title) != "" && (f.Needs == NeedsChange || f.Needs == NeedsContext)
}

// answer gets the finding out of what an agent said. Claude Code is held to the
// schema. The others were asked nicely, so look for it in their text.
func (o *outcome) answer() (finding, bool) {
	var f finding
	if json.Unmarshal(o.structured, &f) == nil && f.ok() {
		return f, true
	}
	text, found := o.result, false
	if over := len(text) - 20_000; over > 0 {
		text = text[over:]
	}
	for {
		i := strings.IndexByte(text, '{')
		if i < 0 {
			return f, found
		}
		text = text[i:]
		var next finding
		d := json.NewDecoder(strings.NewReader(text))
		if d.Decode(&next) == nil && next.ok() {
			f, found = next, true // the last one counts
			text = text[d.InputOffset():]
		} else {
			text = text[1:]
		}
	}
}

func (m *Manager) ideaFile(id string) string { return filepath.Join(m.dir, "ideas", id+".json") }

func (m *Manager) readIdea(id string) (Idea, error) {
	var i Idea
	if !validID(id) {
		return i, errors.New("no such suggestion")
	}
	b, err := os.ReadFile(m.ideaFile(id))
	if err != nil {
		return i, errors.New("no such suggestion")
	}
	if err := json.Unmarshal(b, &i); err != nil || i.ID != id {
		return i, errors.New("that suggestion cannot be read")
	}
	return i, nil
}

func (m *Manager) writeIdea(i Idea) error {
	if err := os.MkdirAll(filepath.Join(m.dir, "ideas"), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return err
	}
	return gitx.WriteFile(m.ideaFile(i.ID), b, 0o600)
}

// change updates one idea. mu may be held when calling it, never the other way
// around.
func (m *Manager) change(id string, fn func(*Idea)) error {
	m.ideaMu.Lock()
	defer m.ideaMu.Unlock()
	i, err := m.readIdea(id)
	if err != nil {
		return err
	}
	fn(&i)
	return m.writeIdea(i)
}

// current corrects an idea for what became of its run. Call it with mu held.
func (m *Manager) current(i Idea) Idea {
	r := m.runs[i.Run]
	switch {
	case i.Status == Thinking && (r == nil || r.Status != Running):
		i.Status, i.Note = Open, "the agent stopped before it was done"
	case i.Status == Noted && r != nil && (r.Status == Failed || r.Status == Stopped):
		i.Run = "" // that one got nowhere, so the next run gets it
	}
	return i
}

// ideas lists all of them, newest first. Call it with mu held.
func (m *Manager) ideas() []Idea {
	out := []Idea{}
	names, _ := filepath.Glob(filepath.Join(m.dir, "ideas", "*.json"))
	for _, n := range names {
		if i, err := m.readIdea(strings.TrimSuffix(filepath.Base(n), ".json")); err == nil {
			out = append(out, m.current(i))
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Created != out[b].Created {
			return out[a].Created > out[b].Created
		}
		return out[a].ID > out[b].ID
	})
	return out
}

// Ideas lists the suggestions, newest first.
func (m *Manager) Ideas() []Idea {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	return m.ideas()
}

// Idea returns one suggestion.
func (m *Manager) Idea(id string) (Idea, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sync()
	i, err := m.readIdea(id)
	if err != nil {
		return i, err
	}
	return m.current(i), nil
}

func (m *Manager) newIdea(i Idea) (Idea, error) {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return i, err
	}
	i.ID, i.Status, i.Created = hex.EncodeToString(raw), Open, time.Now().Unix()
	m.ideaMu.Lock()
	defer m.ideaMu.Unlock()
	return i, m.writeIdea(i)
}

// AddIdea saves what a person suggested and has an agent check what it takes.
// The suggestion is kept also when there is no agent to do that.
func (m *Manager) AddIdea(text string, w Means, extra string) (Idea, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Idea{}, errors.New("what is the suggestion?")
	}
	if len(text) > maxIdea {
		return Idea{}, fmt.Errorf("that is a lot for one suggestion, keep it under %d characters", maxIdea)
	}
	title, _, _ := strings.Cut(text, "\n")
	i, err := m.newIdea(Idea{Means: w, By: Person, Title: clip(strings.TrimSpace(title), 80), Text: text})
	if err != nil {
		return i, err
	}
	m.stuck(i.ID, m.think(i, extra))
	return m.Idea(i.ID)
}

// AskIdea has an agent come up with a suggestion.
func (m *Manager) AskIdea(w Means, extra string) (Idea, error) {
	i, err := m.newIdea(Idea{Means: w, By: Agent})
	if err != nil {
		return i, err
	}
	if err := m.think(i, extra); err != nil {
		_ = os.Remove(m.ideaFile(i.ID)) // there is nothing in it to keep
		return Idea{}, err
	}
	return m.Idea(i.ID)
}

// think starts the run that checks an idea, or comes up with one.
func (m *Manager) think(i Idea, extra string) error {
	o := Options{Kind: CheckIdea, Runner: i.Runner, Model: i.Model, Prompt: "Check the suggestion: " + i.Title + "\n\n" + i.Text}
	if i.Text == "" {
		o.Kind, o.Prompt = SuggestOne, "Suggest something for the project"
	}
	_, err := m.start(o, extra, nil, origin{idea: i.ID})
	return err
}

// carryOut does what an idea takes: tell the next agent, or start one.
func (m *Manager) carryOut(id string) error {
	i, err := m.readIdea(id)
	if err != nil {
		return err
	}
	if i.Needs == NeedsContext {
		return m.change(id, func(i *Idea) { i.Status, i.Run, i.Note = Noted, "", "" })
	}
	guide, err := project.TaskGuide(m.repo)
	if err != nil {
		return err
	}
	o := Options{Kind: "task", Runner: i.Runner, Model: i.Model, Level: known(i.Level), Commands: i.Commands, Network: i.Network, Prompt: i.Title + "\n\n" + i.brief()}
	_, err = m.start(o, "## Task files\n\nOnly for when the job is to add or change tasks.\n\n"+guide, nil, origin{idea: id})
	return err
}

// brief is what the agent that gets the idea is told.
func (i Idea) brief() string {
	switch {
	case i.Job == "":
		return i.Text
	case i.By == Person:
		return "In the person's own words:\n\n> " + strings.ReplaceAll(i.Text, "\n", "\n> ") + "\n\nAn agent looked into it:\n\n" + i.Job
	}
	return i.Text + "\n\n" + i.Job
}

// Decide is a person's answer to an idea.
func (m *Manager) Decide(id, action string, w Means, extra string) error {
	i, err := m.Idea(id)
	if err != nil {
		return err
	}
	if i.Status == Thinking {
		return errors.New("an agent is still thinking about that one")
	}
	if action == "delete" {
		m.ideaMu.Lock()
		defer m.ideaMu.Unlock()
		return os.Remove(m.ideaFile(id))
	}
	if i.Status == Doing {
		if r, err := m.Get(i.Run); err == nil && r.Status != Failed && r.Status != Stopped && r.Status != Done {
			return errors.New("there is a run for that already, see " + r.ID)
		}
	}
	switch action {
	case "accept", NeedsChange, NeedsContext:
		err := m.change(id, func(i *Idea) {
			i.Means = w.or(i.Means)
			if action != "accept" {
				i.Needs = action
			}
		})
		if err != nil {
			return err
		}
		return m.carryOut(id)
	case "await":
		return m.change(id, func(i *Idea) { i.Status, i.Run, i.Note = Awaiting, "", "" })
	case "refuse":
		return m.change(id, func(i *Idea) { i.Status, i.Run, i.Note = Refused, "", "" })
	case "retry":
		i.Means = w.or(i.Means)
		if err := m.change(id, func(was *Idea) { was.Means = i.Means }); err != nil {
			return err
		}
		return m.think(i, extra)
	}
	return errors.New("unknown action")
}

// attach ties an idea to the run that is about to start on it. The function it
// returns takes that back. Call it with mu held.
func (m *Manager) attach(id string, run *Run) (func(), error) {
	var was Idea
	err := m.change(id, func(i *Idea) {
		was = *i
		i.Status, i.Run, i.Note = Doing, run.ID, ""
		if run.Kind != "task" {
			i.Status = Thinking
		}
	})
	return func() { _ = m.change(id, func(i *Idea) { *i = was }) }, err
}

// notes tells a run what people wanted the next agent to know. Runs that can
// act on it take the notes along, so that the one after does not get them
// again. Call it with mu held.
func (m *Manager) notes(run *Run, take bool) string {
	var s strings.Builder
	for _, i := range m.ideas() {
		if i.Status != Noted || i.Run != "" {
			continue
		}
		if take && m.change(i.ID, func(i *Idea) { i.Run = run.ID }) != nil {
			continue
		}
		if s.Len() == 0 {
			s.WriteString("\n## Good to know\n\nThe person wants whoever does the next job to take this into account where it matters. It is not a job by itself.\n")
		}
		fmt.Fprintf(&s, "\n### %s\n\n%s\n", i.Title, i.brief())
	}
	return s.String()
}

// release gives up what a run was doing for ideas, because it is thrown away.
// Call it with mu held.
func (m *Manager) release(run *Run) {
	for _, i := range m.ideas() {
		if i.Run != run.ID {
			continue
		}
		_ = m.change(i.ID, func(i *Idea) {
			switch i.Status {
			case Noted:
				i.Run = ""
			case Doing:
				i.Status, i.Run, i.Note = Awaiting, "", "the run for it was discarded"
			}
		})
	}
}

// settle writes down what an agent made of an idea. It reports whether the idea
// should be carried out right away, and replaces the result with something a
// person can read.
func (m *Manager) settle(run *Run, status, note string, res *outcome, store *guard.Store) bool {
	if run.Idea == "" || (run.Kind != CheckIdea && run.Kind != SuggestOne) {
		return false
	}
	f, ok := res.answer()
	if store != nil {
		f.Title, f.Text, f.Job, note = store.Redact(f.Title), store.Redact(f.Text), store.Redact(f.Job), store.Redact(note)
		res.result = store.Redact(res.result)
	}
	said := strings.TrimSpace(res.result)
	if ok {
		f.Title = clip(strings.Join(strings.Fields(f.Title), " "), 120)
		res.result = "## " + f.Title + "\n\n" + f.Text + "\n\n" + f.Job
	}
	next := false
	err := m.change(run.Idea, func(i *Idea) {
		i.Status, i.Note = Open, note
		switch {
		case status == Stopped:
		case status != Done && status != Review:
			i.Note = strings.TrimPrefix(strings.TrimSpace(note+": "+clip(said, 300)), ": ")
		case run.Kind == SuggestOne && ok:
			i.Title, i.Text, i.Needs, i.Level, i.Job = f.Title, f.Text, f.Needs, known(f.Level), f.Job
		case run.Kind == SuggestOne && said != "":
			title, _, _ := strings.Cut(strings.TrimLeft(said, "#* "), "\n")
			i.Title, i.Text, i.Needs = clip(title, 80), clip(said, maxIdea), NeedsChange
		case run.Kind == SuggestOne:
			i.Note = "the agent had nothing to say"
		case ok:
			i.Title, i.Why, i.Needs, i.Level, i.Job = f.Title, f.Text, f.Needs, known(f.Level), f.Job
			if next = f.Needs == NeedsChange; !next {
				i.Status, i.Run = Noted, ""
			}
		default:
			i.Why, i.Note = clip(said, maxIdea), "the agent did not say clearly what this takes, so that is up to you"
		}
	})
	return next && err == nil
}

// stuck notes why an idea did not get any further, if there is a reason.
func (m *Manager) stuck(id string, why error) {
	if why != nil {
		_ = m.change(id, func(i *Idea) { i.Note = why.Error() })
	}
}
