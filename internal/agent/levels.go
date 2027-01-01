package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// How much a job asks of the one who does it. Whoever has read the project says
// so, and the level picks the model: the cheapest one that can do the job.
const (
	Light  = "light"
	Normal = "normal"
	Heavy  = "heavy"
)

// Levels lists them from cheap to expensive.
var Levels = []string{Light, Normal, Heavy}

// Route is what a level means for a runner. Empty fields leave it to the runner.
type Route struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"` // Claude Code only
}

// Short names, so that a new version of a model is used once the runner knows
// it. Other runners use their own default until a person fills this in.
var defaultRoutes = map[string]map[string]Route{
	"claude": {Light: {"haiku", "medium"}, Normal: {"sonnet", "medium"}, Heavy: {"opus", "high"}},
}

const levelGuide = `level is how much the job asks of the agent that does it, and picks the model:
- light: small, completely described, in one or two files, and easy to see if it went right
- normal: most things
- heavy: hard to get right, touches many parts, or a mistake would be easy to miss, such as in concurrency, security or moving data
`

var (
	modelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,99}$`) // never something that looks like a flag
	efforts = []string{"", "low", "medium", "high", "xhigh", "max"}
)

func (r Route) check() error {
	if r.Model != "" && !modelRe.MatchString(r.Model) {
		return fmt.Errorf("%q is not the name of a model", r.Model)
	}
	if !slices.Contains(efforts, r.Effort) {
		return fmt.Errorf("unknown effort %q", r.Effort)
	}
	return nil
}

// known drops a level an agent made up.
func known(level string) string {
	if slices.Contains(Levels, level) {
		return level
	}
	return ""
}

// harder is the next level up, for when a job turned out to be too much.
func harder(level string) string {
	return Levels[min(slices.Index(Levels, level)+1, len(Levels)-1)]
}

func (m *Manager) routesFile() string { return filepath.Join(m.configDir, "models.json") }

func (m *Manager) ownRoutes() (map[string]map[string]Route, error) {
	out := map[string]map[string]Route{}
	b, err := os.ReadFile(m.routesFile())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", m.routesFile(), err)
	}
	return out, nil
}

// Routes says which model each level gets, for the runners that have any. The
// person's own choices are in their config: a repository has no say in this.
func (m *Manager) Routes() (map[string]map[string]Route, error) {
	out, err := m.ownRoutes()
	if err != nil {
		return nil, err
	}
	for id, routes := range defaultRoutes {
		if out[id] == nil {
			out[id] = routes
		}
	}
	return out, nil
}

// SetRoutes changes the models of a runner. Without any it is back to normal.
func (m *Manager) SetRoutes(runner string, routes map[string]Route) error {
	if !slices.ContainsFunc(Runners(m.configDir), func(r Runner) bool { return r.ID == runner }) {
		return fmt.Errorf("there is no agent called %q", runner)
	}
	for level, r := range routes {
		if known(level) == "" {
			return fmt.Errorf("unknown level %q", level)
		}
		if err := r.check(); err != nil {
			return err
		}
	}
	all, err := m.ownRoutes()
	if err != nil {
		return err
	}
	if all[runner] = routes; len(routes) == 0 {
		delete(all, runner)
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.configDir, 0o700); err != nil {
		return err
	}
	return gitx.WriteFile(m.routesFile(), b, 0o600)
}

// route settles the level of a run, and the model that comes with it. A model a
// person picked always wins.
func (m *Manager) route(k Kind, o *Options) (Route, error) {
	if o.Level == "" {
		if o.Level = k.level; o.Level == "" {
			o.Level = Normal
		}
	}
	if known(o.Level) == "" {
		return Route{}, fmt.Errorf("unknown level %q, use light, normal or heavy", o.Level)
	}
	if o.Model != "" {
		r := Route{Model: o.Model}
		return r, r.check()
	}
	all, err := m.Routes()
	if err != nil {
		return Route{}, err
	}
	r := all[o.Runner][o.Level]
	return r, r.check()
}

// How a job went, as far as that says something about the model.
const (
	wentIn    = "merged"
	wentWrong = "failed" // the tests did not pass
	thrownOut = "discarded"
)

type score struct {
	Time    int64   `json:"time"`
	Run     string  `json:"run"`
	Runner  string  `json:"runner"`
	Level   string  `json:"level"`
	Model   string  `json:"model"`
	Outcome string  `json:"outcome"`
	Cost    float64 `json:"cost_usd,omitempty"`
}

func (m *Manager) scoreFile() string { return filepath.Join(m.dir, "scores.jsonl") }

// keepScore writes down how a run ended. The runs themselves are thrown away at
// some point, this is not. Runs from before there were levels do not count.
func (m *Manager) keepScore(r *Run, outcome string) {
	if k, _ := KindByID(r.Kind); !k.Edits || k.apply || r.Level == "" {
		return
	}
	b, err := json.Marshal(score{time.Now().Unix(), r.ID, r.Runner, r.Level, r.Used, outcome, r.CostUSD})
	if err != nil {
		return
	}
	f, err := os.OpenFile(m.scoreFile(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// Tally is how a model does at a level.
type Tally struct {
	Runner    string  `json:"runner"`
	Level     string  `json:"level"`
	Model     string  `json:"model"`
	Merged    int     `json:"merged"`
	Failed    int     `json:"failed"`
	Discarded int     `json:"discarded"`
	Cost      float64 `json:"cost_usd"` // of the merged ones
}

// Scores adds up how the models did in this project.
func (m *Manager) Scores() []Tally {
	out := []Tally{}
	f, err := os.Open(m.scoreFile())
	if err != nil {
		return out
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var s score
		if json.Unmarshal(sc.Bytes(), &s) != nil {
			continue
		}
		i := slices.IndexFunc(out, func(t Tally) bool { return t.Runner == s.Runner && t.Level == s.Level && t.Model == s.Model })
		if i < 0 {
			i, out = len(out), append(out, Tally{Runner: s.Runner, Level: s.Level, Model: s.Model})
		}
		switch s.Outcome {
		case wentIn:
			out[i].Merged++
			out[i].Cost += s.Cost
		case wentWrong:
			out[i].Failed++
		case thrownOut:
			out[i].Discarded++
		}
	}
	return out
}
