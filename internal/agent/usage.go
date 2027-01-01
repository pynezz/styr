package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// Limit is how much of a plan is used, and when that starts over.
type Limit struct {
	Kind     string  `json:"kind"` // session, weekly_all and so on
	Percent  float64 `json:"percent"`
	ResetsAt int64   `json:"resets_at,omitempty"` // 0 while nothing has been used
}

// Usage is what the tool of a provider says about the person's plan. The first
// limit is the one that starts over soonest.
type Usage struct {
	Runner  string  `json:"runner"`
	Limits  []Limit `json:"limits"`
	Extra   bool    `json:"extra"`             // going over the limit costs money
	Checked int64   `json:"checked"`           // when Limits were read
	Problem string  `json:"problem,omitempty"` // why they could not be read this time
}

// metered reports whether styr knows how to ask about usage.
func (r Runner) metered() bool { return r.Available && (r.ID == "claude" || len(r.Usage) > 0) }

type meter struct {
	last  Usage
	tried time.Time
}

// Usage asks how much of the plan is used, unless that was done less than
// maxAge ago. Old numbers are kept when asking does not work.
func (m *Manager) Usage(runner string, maxAge time.Duration) (Usage, error) {
	var rn *Runner
	for _, c := range Runners(m.configDir) {
		if c.ID == runner && c.metered() {
			rn = &c
		}
	}
	if rn == nil {
		return Usage{}, fmt.Errorf("styr cannot read the usage of %q", runner)
	}
	m.meterMu.Lock() // also while asking, so that nobody asks twice
	defer m.meterMu.Unlock()
	if m.meters == nil {
		m.meters = map[string]*meter{}
	}
	t := m.meters[runner]
	if t == nil {
		t = &meter{last: Usage{Runner: runner, Limits: []Limit{}}}
		m.meters[runner] = t
	}
	if time.Since(t.tried) < maxAge {
		return t.last, nil
	}
	t.tried = time.Now()
	u, err := ask(*rn)
	if err != nil {
		t.last.Problem = err.Error()
		return t.last, nil
	}
	u.Runner, u.Checked = runner, time.Now().Unix()
	t.last = u
	return u, nil
}

// Metered lists the runners whose usage can be read.
func (m *Manager) Metered() []string {
	out := []string{}
	for _, r := range Runners(m.configDir) {
		if r.metered() {
			out = append(out, r.ID)
		}
	}
	return out
}

func ask(rn Runner) (Usage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := rn.Usage
	if rn.ID == "claude" {
		// Claude Code answers this by itself: no model, no cost. It uses its own
		// login, which styr never sees. Without settings no hooks run either.
		args = []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--setting-sources=", "--strict-mcp-config", "--tools=", "--no-session-persistence", "/usage"}
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = os.TempDir() // not about any project
	out, err := cmd.Output()
	if rn.ID != "claude" {
		if err != nil {
			return Usage{}, errors.New("its usage command failed: " + err.Error())
		}
		var u Usage
		if json.Unmarshal(out, &u) != nil || len(u.Limits) == 0 {
			return Usage{}, errors.New("its usage command did not print any limits")
		}
		return u, nil
	}
	return claudeUsage(out, err)
}

// claudeUsage reads what Claude Code answers to /usage.
func claudeUsage(out []byte, failed error) (Usage, error) {
	for _, l := range bytes.Split(out, []byte("\n")) {
		var e struct {
			Report *struct {
				Rate *struct {
					Limits []struct {
						Kind     string  `json:"kind"`
						Percent  float64 `json:"percent"`
						ResetsAt string  `json:"resets_at"`
					} `json:"limits"`
					Extra *struct {
						Enabled bool `json:"is_enabled"`
					} `json:"extra_usage"`
				} `json:"rate_limits"`
			} `json:"usage_report"`
		}
		if json.Unmarshal(l, &e) != nil || e.Report == nil {
			continue
		}
		if e.Report.Rate == nil || len(e.Report.Rate.Limits) == 0 {
			break
		}
		u := Usage{Limits: []Limit{}, Extra: e.Report.Rate.Extra != nil && e.Report.Rate.Extra.Enabled}
		for _, r := range e.Report.Rate.Limits {
			n := Limit{Kind: r.Kind, Percent: r.Percent}
			if t, err := time.Parse(time.RFC3339, r.ResetsAt); err == nil {
				n.ResetsAt = t.Unix()
			}
			if r.Kind == "session" {
				u.Limits = append([]Limit{n}, u.Limits...)
			} else {
				u.Limits = append(u.Limits, n)
			}
		}
		return u, nil
	}
	if failed != nil {
		return Usage{}, errors.New("Claude Code did not answer: " + failed.Error())
	}
	return Usage{}, errors.New("Claude Code says nothing about a plan. It has to be logged in with a subscription, and recent")
}
