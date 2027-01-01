package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/box"
	"github.com/pynezz/styr/internal/gitx"
)

// Shift is a stretch of work without a person. A coordinator keeps finding jobs
// and agents carry them out, until the part of the plan that was handed over is
// used up or starts over. What they make waits for review like anything else.
type Shift struct {
	Means
	Share   int      `json:"share"` // percent of what was left
	From    float64  `json:"from"`  // used when it started
	Until   float64  `json:"until"` // used when it stops
	Used    float64  `json:"used"`
	Resets  int64    `json:"resets,omitempty"`
	Status  string   `json:"status"`
	Note    string   `json:"note,omitempty"`
	Started int64    `json:"started"`
	Ended   int64    `json:"ended,omitempty"`
	Runs    []string `json:"runs"` // the jobs, without the coordinator
	PID     int      `json:"pid"`
}

// How a shift goes, and how it ended.
const (
	Working = "working"
	Reached = "reached" // used what it was given
	Reset   = "reset"   // the plan started over first
	Idle    = "idle"    // nothing useful left to do
	Halted  = "halted"  // by a person
	Broken  = "broken"
)

const (
	tooLittle   = 2.0             // percent an agent can do nothing with
	careful     = 95.0            // as far as it goes when more would cost money, and for the other limits
	nearby      = 10.0            // percent left where it starts to look more often
	lastCall    = 3 * time.Minute // no new jobs this close to the reset
	blind       = 10 * time.Minute
	rolledOver  = 10 * time.Minute // the reset time itself can move a little
	maxFailures = 3
)

// pace is how often a shift looks around. Tests are in more of a hurry.
type pace struct{ tick, usage time.Duration }

var normalPace = pace{2 * time.Second, time.Minute}

func (m *Manager) shiftFile() string { return filepath.Join(m.dir, "shift.json") }

// Shift returns the current shift, or else the last one.
func (m *Manager) Shift() *Shift {
	m.shiftMu.Lock()
	defer m.shiftMu.Unlock()
	return m.readShift()
}

func (m *Manager) readShift() *Shift {
	b, err := os.ReadFile(m.shiftFile())
	var s Shift
	if err != nil || json.Unmarshal(b, &s) != nil {
		return nil
	}
	if s.Runs == nil {
		s.Runs = []string{}
	}
	if s.Status == Working && m.offDuty == nil && (s.PID == os.Getpid() || !alive(s.PID)) {
		s.Status, s.Note = Halted, "styr was closed"
	}
	return &s
}

func (m *Manager) saveShift(s Shift) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return gitx.WriteFile(m.shiftFile(), b, 0o600)
}

// StartShift hands over a share of what is left of the plan. about gathers what
// a run needs to know.
func (m *Manager) StartShift(w Means, share int, about func(Options) (string, error)) (Shift, error) {
	if share < 1 || share > 100 {
		return Shift{}, errors.New("hand over something between 1 and 100 percent")
	}
	if !m.repo.HasHead() {
		return Shift{}, errors.New("make a first commit before starting agents")
	}
	if w.Commands || w.Network {
		if err := box.Ready(); err != nil {
			return Shift{}, err
		}
	}
	u, err := m.Usage(w.Runner, 10*time.Second)
	if err != nil {
		return Shift{}, err
	}
	if u.Problem != "" || len(u.Limits) == 0 {
		return Shift{}, errors.New("the usage cannot be read right now: " + u.Problem)
	}
	l := u.Limits[0]
	s := Shift{Means: w, Share: share, From: l.Percent, Used: l.Percent, Resets: l.ResetsAt, Status: Working, Started: time.Now().Unix(), Runs: []string{}, PID: os.Getpid()}
	s.Until = l.Percent + (100-l.Percent)*float64(share)/100
	if u.Extra {
		s.Until = min(s.Until, careful)
	}
	if s.Until-s.From < tooLittle {
		return Shift{}, errors.New("that is too little for an agent to do anything with")
	}
	if l.ResetsAt != 0 && time.Until(time.Unix(l.ResetsAt, 0)) < lastCall {
		return Shift{}, errors.New("the plan starts over in a moment, try again after that")
	}
	if why := full(u); why != "" {
		return Shift{}, errors.New(why)
	}

	m.mu.Lock()
	closed := m.closed
	if !closed {
		m.wg.Add(1)
	}
	m.mu.Unlock()
	if closed {
		return Shift{}, errClosed
	}
	m.shiftMu.Lock()
	defer m.shiftMu.Unlock()
	if old := m.readShift(); m.offDuty != nil || (old != nil && old.Status == Working) {
		m.wg.Done()
		return Shift{}, errors.New("there is a shift going on already")
	}
	if err := m.saveShift(s); err != nil {
		m.wg.Done()
		return Shift{}, err
	}
	m.offDuty = make(chan struct{})
	go m.work(s, about, m.offDuty)
	return s, nil
}

// StopShift sends everybody home.
func (m *Manager) StopShift() error {
	m.shiftMu.Lock()
	defer m.shiftMu.Unlock()
	if m.offDuty == nil {
		if s := m.readShift(); s != nil && s.Status == Working {
			return errors.New("another styr is running that shift, stop it there")
		}
		return errors.New("there is no shift going on")
	}
	select {
	case <-m.offDuty:
	default:
		close(m.offDuty)
	}
	return nil
}

// full says which of the other limits is in the way, if one is.
func full(u Usage) string {
	for _, l := range u.Limits[1:] {
		// Limits for a single model do not stop the others.
		if l.Kind != "weekly_scoped" && l.Percent >= careful {
			return fmt.Sprintf("another limit of your plan is at %.0f%%, and the rest of that is for you", l.Percent)
		}
	}
	return ""
}

// crew is what a shift keeps track of.
type crew struct {
	plan     string          // the coordinator's run
	jobs     map[string]bool // runs going on
	queue    []Job
	failures int  // in a row
	news     bool // something finished since the coordinator last looked
}

func (m *Manager) work(s Shift, about func(Options) (string, error), stop chan struct{}) {
	defer m.wg.Done()
	c := crew{jobs: map[string]bool{}, news: true}
	p := m.pace
	if p.tick == 0 {
		p = normalPace
	}
	asked, seen := time.Now(), time.Now()
	for s.Status == Working {
		select {
		case <-stop:
			s.Status = Halted
			continue
		case <-time.After(p.tick):
		}
		every := p.usage
		if s.Until-s.Used < nearby { // three agents can go through a lot in a minute
			every /= 3
		}
		if time.Since(asked) >= every {
			asked = time.Now()
			u, err := m.Usage(s.Runner, every/2)
			if err == nil && u.Problem == "" && len(u.Limits) > 0 {
				seen = time.Now()
				l := u.Limits[0]
				over := s.Resets != 0 && l.ResetsAt > s.Resets+int64(rolledOver.Seconds())
				switch why := full(u); {
				case over:
					s.Status = Reset
				case why != "":
					s.Status, s.Used, s.Note = Reached, l.Percent, why
				default:
					s.Used = l.Percent
					if s.Resets == 0 {
						s.Resets = l.ResetsAt
					}
				}
			}
		}
		left := blind // as good as forever
		if s.Resets != 0 {
			left = time.Until(time.Unix(s.Resets, 0))
		}
		switch {
		case s.Status != Working:
		case left <= 0:
			s.Status = Reset
		case s.Used >= s.Until:
			s.Status = Reached
		case time.Since(seen) > blind:
			s.Status, s.Note = Broken, "the usage could not be read for a while, so it is not safe to go on"
		default:
			m.manage(&s, &c, about, s.Until-s.Used >= tooLittle && left > lastCall)
		}
		m.shiftMu.Lock()
		_ = m.saveShift(s)
		m.shiftMu.Unlock()
	}

	why := map[string]string{
		Reached: "stopped because the usage you handed over is used up, so this may not be finished",
		Reset:   "stopped because your plan started over, so this may not be finished",
		Halted:  "stopped with the shift, so this may not be finished",
	}[s.Status]
	if why == "" {
		why = "stopped with the shift: " + s.Note
	}
	for id := range c.jobs {
		m.halt(id, why)
	}
	m.halt(c.plan, why)
	s.Ended = time.Now().Unix()
	m.shiftMu.Lock()
	defer m.shiftMu.Unlock()
	_ = m.saveShift(s)
	m.offDuty = nil
}

// manage looks at what finished and starts what is next.
func (m *Manager) manage(s *Shift, c *crew, about func(Options) (string, error), more bool) {
	failed := func(r Run) {
		if c.failures++; c.failures >= maxFailures {
			s.Status, s.Note = Broken, fmt.Sprintf("%d jobs in a row did not work out. The last one said: %s", maxFailures, clip(strings.TrimSpace(r.Note+" "+r.Result), 300))
		}
	}
	for id := range c.jobs {
		r, err := m.Get(id)
		if err == nil && r.Status == Running {
			continue
		}
		delete(c.jobs, id)
		c.news = true
		if r.Status == Failed || r.Status == Blocked {
			failed(r)
		} else {
			c.failures = 0
		}
	}
	if r, err := m.Get(c.plan); c.plan != "" && (err != nil || r.Status != Running) {
		c.plan = ""
		switch {
		case r.Plan != nil:
			c.queue = r.Plan.Jobs
		case r.Status != Stopped: // no list of jobs, so ask again
			c.news = true
			failed(r)
		}
	}
	if s.Status != Working {
		return
	}
	if !more {
		if len(c.jobs) == 0 && c.plan == "" && s.Until-s.Used < tooLittle {
			s.Status = Reached
		}
		return // what is under way may finish
	}
	for len(c.queue) > 0 && len(c.jobs) < m.Max {
		j := c.queue[0]
		if k, ok := KindByID(j.Kind); !ok || k.Hidden || strings.TrimSpace(j.Prompt) == "" {
			c.queue = c.queue[1:]
			continue
		}
		o := Options{Kind: j.Kind, Runner: s.Runner, Model: s.Model, Level: known(j.Level), Commands: s.Commands, Network: s.Network, TaskID: j.TaskID, Prompt: strings.TrimSpace(j.Title) + "\n\n" + j.Prompt}
		extra, err := about(o)
		if err != nil { // the coordinator made up a task
			o.TaskID, extra = "", ""
		}
		r, err := m.start(o, extra, nil, origin{shift: true})
		if errors.Is(err, errBusy) || errors.Is(err, errClosed) {
			return
		}
		c.queue = c.queue[1:]
		if err != nil {
			s.Status, s.Note = Broken, err.Error()
			return
		}
		c.jobs[r.ID] = true
		s.Runs = append(s.Runs, r.ID)
	}
	if len(c.queue) > 0 || c.plan != "" || len(c.jobs) >= m.Max {
		return
	}
	if !c.news {
		if len(c.jobs) == 0 {
			s.Status, s.Note = Idle, "the coordinator found nothing useful left that does not wait for you"
		}
		return
	}
	o := Options{Kind: "coordinator", Runner: s.Runner, Model: s.Model, Prompt: m.orders(s)}
	extra, err := about(o)
	if err != nil {
		s.Status, s.Note = Broken, err.Error()
		return
	}
	r, err := m.start(o, extra, nil, origin{shift: true})
	switch {
	case errors.Is(err, errBusy), errors.Is(err, errClosed):
	case err != nil:
		s.Status, s.Note = Broken, err.Error()
	default:
		c.plan, c.news = r.ID, false
	}
}

// orders is what the coordinator of a shift is told.
func (m *Manager) orders(s *Shift) string {
	var b strings.Builder
	b.WriteString("Find the next jobs for the autonomous shift\n\nThe person is not here. They handed over a part of their plan's usage to get useful work done on this project")
	if s.Resets != 0 {
		fmt.Fprintf(&b, ", and there are about %d minutes left to use it", int(time.Until(time.Unix(s.Resets, 0)).Minutes()))
	}
	fmt.Fprintf(&b, ". Agents start on the jobs you propose right away, up to %d at the same time, without anybody reading them first. So write each one out completely.\n\nNothing they make goes in before the person has reviewed it. No job can build on something that is still waiting for that. Start with the open tasks, in order of importance. After that: what the plan calls for, bugs, missing tests, docs that are wrong. Keep each job small enough to finish well within the time, and easy to review.\n\n", m.Max)
	if !s.Commands && !s.Network {
		b.WriteString("The agents cannot run commands on this shift, so leave out what cannot be done without.\n\n")
	}
	b.WriteString("Use the time well, but do not make up work to fill it. If nothing useful is left that does not wait for the person, propose no jobs at all.\n")
	title := "\nDone on this shift so far. Do not propose it again, but do act on what it found:\n\n"
	for _, id := range s.Runs {
		r, err := m.Get(id)
		if err != nil || r.Status == Running {
			continue
		}
		name, _, _ := strings.Cut(r.Prompt, "\n")
		fmt.Fprintf(&b, "%s- %s (%s, %s): %s\n", title, name, r.Kind, r.Status, strings.Join(strings.Fields(clip(r.Result, 1500)), " "))
		title = ""
	}
	return b.String()
}

// halt stops a run for a reason. What it has made by then waits for review.
func (m *Manager) halt(id, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stop, ok := m.cancel[id]; ok && m.runs[id].Status == Running {
		m.runs[id].halted = why
		stop()
	}
}

// jobs finds a coordinator's plan in what it said, for tools that cannot be
// held to a form.
func (o *outcome) jobs() *Plan {
	text := o.result
	if over := len(text) - 40_000; over > 0 {
		text = text[over:]
	}
	var found *Plan
	for i := strings.IndexByte(text, '{'); i >= 0; i = strings.IndexByte(text, '{') {
		text = text[i:]
		var p Plan
		d := json.NewDecoder(strings.NewReader(text))
		if d.Decode(&p) == nil && p.Jobs != nil {
			found, text = &p, text[d.InputOffset():]
		} else {
			text = text[1:]
		}
	}
	if found != nil && len(found.Jobs) > 6 {
		found.Jobs = slices.Clone(found.Jobs[:6])
	}
	return found
}
