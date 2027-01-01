package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// What Claude Code 2.1.358 prints, shortened.
const claudeSays = `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[]},"usage_report":{"rate_limits":{"limits":[{"kind":"weekly_all","percent":9,"resets_at":"2027-01-07T22:00:00+00:00"},{"kind":"session","percent":13,"resets_at":"2027-01-02T03:10:00+00:00"},{"kind":"weekly_scoped","percent":0,"resets_at":null}],"extra_usage":{"is_enabled":true}}}}
{"type":"result","result":"…"}
`

func TestClaudeUsage(t *testing.T) {
	u, err := claudeUsage([]byte(claudeSays), nil)
	if err != nil || len(u.Limits) != 3 || u.Limits[0] != (Limit{"session", 13, 1798859400}) || u.Limits[1].Percent != 9 || u.Limits[2].ResetsAt != 0 || !u.Extra {
		t.Fatalf("%+v %v", u, err)
	}
	for _, out := range []string{"", "not json", `{"type":"assistant","usage_report":{"rate_limits":null}}`} {
		if _, err := claudeUsage([]byte(out), nil); err == nil {
			t.Errorf("%q was fine", out)
		}
	}
	if _, err := claudeUsage(nil, errors.New("exit status 1")); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Error(err)
	}
}

// shiftManager has an agent whose jobs run the given script. Its usage is what
// is in the file "usage", as percent and seconds until the reset.
func shiftManager(t *testing.T, script string) (*Manager, func(percent float64, resets int64, more ...string)) {
	t.Helper()
	conf, dir := t.TempDir(), t.TempDir()
	for k, v := range map[string]string{"STYR_CONFIG_DIR": conf, "STYR_CACHE_DIR": t.TempDir(), "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull} {
		t.Setenv(k, v)
	}
	fake := filepath.Join(conf, "fake.sh")
	_ = os.WriteFile(fake, []byte("#!/bin/sh\nn=$(mktemp \"$STYR_CONFIG_DIR/$STYR_KIND.XXXXXX\")\ncat > \"$n\"\n"+script), 0o755)
	cfg, _ := json.Marshal(map[string]any{"fake": map[string]any{"name": "Fake", "command": []string{fake}, "usage": []string{"cat", filepath.Join(conf, "usage")}}})
	_ = os.WriteFile(filepath.Join(conf, "runners.json"), cfg, 0o600)
	for _, a := range [][]string{{"init", "-q"}, {"config", "user.name", "t"}, {"config", "user.email", "t@example.invalid"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(r)
	if err != nil {
		t.Fatal(err)
	}
	m.pace = pace{5 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(m.Close)
	return m, func(percent float64, resets int64, more ...string) {
		tmp := filepath.Join(conf, "usage.tmp")
		_ = os.WriteFile(tmp, []byte(fmt.Sprintf(`{"limits":[{"kind":"session","percent":%g,"resets_at":%d}%s]}`, percent, resets, strings.Join(more, ""))), 0o600)
		_ = os.Rename(tmp, filepath.Join(conf, "usage")) // never half written
	}
}

func plan(jobs ...string) string {
	p := Plan{Summary: "s", Jobs: []Job{}}
	for _, j := range jobs {
		p.Jobs = append(p.Jobs, Job{Title: j, Kind: "task", Prompt: "do " + j})
	}
	b, _ := json.Marshal(p)
	return "echo '" + string(b) + "'"
}

func nothing(Options) (string, error) { return "", nil }

func begin(t *testing.T, m *Manager, share int) Shift {
	t.Helper()
	s, err := m.StartShift(Means{Runner: "fake"}, share, nothing)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

func in(d time.Duration) int64 { return time.Now().Add(d).Unix() }

func working(m *Manager) (jobs int) {
	for _, r := range m.List() {
		if r.Shift && r.Kind == "task" && r.Status == Running {
			jobs++
		}
	}
	return jobs
}

// A job that makes something right away and then takes forever.
const slowJob = `echo "$$" > "job-$$.txt"; touch "$STYR_CONFIG_DIR/wrote.$$"; sleep 20`

func wrote() int {
	n, _ := filepath.Glob(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "wrote.*"))
	return len(n)
}

func TestAShiftStopsWhenItsShareIsUsed(t *testing.T) {
	m, usage := shiftManager(t, "if [ $STYR_KIND = coordinator ]; then "+plan("one", "two", "three", "four")+"; else "+slowJob+"; fi\n")
	usage(50, in(time.Hour))
	if s := begin(t, m, 50); s.From != 50 || s.Until != 75 {
		t.Fatalf("half of what is left is a quarter: %+v", s)
	}
	eventually(t, "three jobs at once", func() bool { return working(m) == 3 && wrote() == 3 })
	if _, err := m.StartShift(Means{Runner: "fake"}, 50, nothing); err == nil {
		t.Fatal("two shifts at once")
	}
	usage(74, in(time.Hour))
	eventually(t, "the new number", func() bool { return m.Shift().Used == 74 })
	if m.Shift().Status != Working || working(m) != 3 {
		t.Fatal("it stopped too early")
	}
	usage(75, in(time.Hour))
	m.Wait()
	s := m.Shift()
	if s.Status != Reached || len(s.Runs) != 3 || s.Ended == 0 {
		t.Fatalf("%+v", s)
	}
	for _, id := range s.Runs {
		// What was made by then is not thrown away, and not let in either.
		if r, _ := m.Get(id); r.Status != Review || !strings.Contains(r.Note, "used up") {
			t.Errorf("%+v", r)
		}
	}
}

func TestAShiftStopsWhenThePlanStartsOver(t *testing.T) {
	m, usage := shiftManager(t, "if [ $STYR_KIND = coordinator ]; then "+plan("one")+"; else "+slowJob+"; fi\n")
	usage(50, in(time.Hour))
	begin(t, m, 100)
	eventually(t, "a job", func() bool { return working(m) == 1 })
	usage(1, in(6*time.Hour))
	m.Wait()
	if s := m.Shift(); s.Status != Reset || s.Used != 50 {
		t.Fatalf("%+v", s)
	}
	// And when the clock says so, without any new numbers.
	m, _ = shiftManager(t, "sleep 20")
	s := Shift{Means: Means{Runner: "fake"}, From: 1, Until: 100, Resets: in(time.Second), Status: Working, Runs: []string{}}
	m.offDuty = make(chan struct{})
	m.wg.Add(1)
	go m.work(s, nothing, m.offDuty)
	m.Wait()
	if s := m.Shift(); s.Status != Reset {
		t.Fatalf("%+v", s)
	}
}

func TestAShiftEndsWhenThereIsNothingLeftToDo(t *testing.T) {
	// The second time the coordinator looks, there is nothing.
	m, usage := shiftManager(t, `if [ $STYR_KIND = coordinator ]; then
if [ -e "$STYR_CONFIG_DIR/asked" ]; then `+plan()+`; else touch "$STYR_CONFIG_DIR/asked"; `+plan("one", "two")+`; fi
else echo "found a bug in x.go"; fi
`)
	usage(10, 0)
	begin(t, m, 100)
	m.Wait()
	s := m.Shift()
	if s.Status != Idle || len(s.Runs) != 2 {
		t.Fatalf("%+v", s)
	}
	prompts, _ := filepath.Glob(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "coordinator.*"))
	all := ""
	for _, p := range prompts {
		b, _ := os.ReadFile(p)
		all += string(b)
	}
	if len(prompts) < 2 || !strings.Contains(all, "- one (task, done): found a bug in x.go") {
		t.Fatal(all)
	}
}

func TestAShiftGivesUpWhenNothingWorks(t *testing.T) {
	for name, script := range map[string]string{
		"jobs":        "if [ $STYR_KIND = coordinator ]; then " + plan("one") + "; else echo no credit; exit 1; fi\n",
		"coordinator": "echo I would rather not\n",
	} {
		t.Run(name, func(t *testing.T) {
			m, usage := shiftManager(t, script)
			usage(10, in(time.Hour))
			begin(t, m, 100)
			m.Wait()
			if s := m.Shift(); s.Status != Broken || !strings.Contains(s.Note, "3 jobs in a row") {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestAPersonCanStopAShiftAndIsNeverInTheQueue(t *testing.T) {
	m, usage := shiftManager(t, "if [ $STYR_KIND = coordinator ]; then "+plan("one", "two", "three")+"; else "+slowJob+"; fi\n")
	usage(10, in(time.Hour))
	begin(t, m, 100)
	eventually(t, "three jobs", func() bool { return working(m) == 3 })
	if _, err := m.Start(Options{Kind: "task", Runner: "fake", Prompt: "mine"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.StopShift(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the end", func() bool { return m.Shift().Status == Halted && working(m) == 0 })
	for _, r := range m.List() {
		if !r.Shift && r.Status != Running {
			t.Fatal("it stopped the person's own run too")
		}
	}
	if err := m.StopShift(); err == nil {
		t.Fatal("stopped twice")
	}
}

func TestClosingDuringAShiftKeepsTheWork(t *testing.T) {
	m, usage := shiftManager(t, "if [ $STYR_KIND = coordinator ]; then "+plan("one")+"; else "+slowJob+"; fi\n")
	usage(10, in(time.Hour))
	begin(t, m, 100)
	eventually(t, "something to keep", func() bool { return wrote() == 1 })
	m.Close()
	s := m.Shift()
	if r, err := m.Get(s.Runs[0]); err != nil || s.Status != Halted || r.Status != Review {
		t.Fatalf("%+v %+v", s, r)
	}
	if _, err := m.StartShift(Means{Runner: "fake"}, 50, nothing); err == nil {
		t.Fatal("started while closing")
	}
}

func TestWhatCannotBeHandedOver(t *testing.T) {
	m, usage := shiftManager(t, "true")
	refuse := func(name string, share int, want string) {
		t.Helper()
		m.meters = nil
		if _, err := m.StartShift(Means{Runner: "fake"}, share, nothing); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	refuse("no numbers", 50, "cannot be read")
	usage(50, in(time.Hour))
	refuse("nothing", 0, "between 1 and 100")
	refuse("next to nothing", 2, "too little")
	usage(50, in(time.Minute))
	refuse("almost over", 50, "starts over in a moment")
	usage(50, in(time.Hour), `,{"kind":"weekly_all","percent":96}`)
	refuse("a full week", 50, "another limit")
	usage(94, in(time.Hour), `],"extra":true,"x":[0`)
	refuse("extra costs money", 100, "too little")
	usage(50, in(time.Hour), `],"extra":true,"x":[0`)
	m.meters = nil
	if s := begin(t, m, 100); s.Until != careful {
		t.Errorf("%+v", s)
	}
}
