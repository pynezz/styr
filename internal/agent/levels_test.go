package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestALevelPicksTheModel(t *testing.T) {
	m, _ := shiftManager(t, "true")
	for _, c := range []struct {
		name  string
		o     Options
		level string
		want  Route
	}{
		{"a plain task", Options{Kind: "task", Runner: "claude"}, Normal, Route{"sonnet", "medium"}},
		{"an easy one", Options{Kind: "task", Runner: "claude", Level: Light}, Light, Route{"haiku", "medium"}},
		{"an audit", Options{Kind: "security-audit", Runner: "claude"}, Heavy, Route{"opus", "high"}},
		{"the coordinator", Options{Kind: "coordinator", Runner: "claude"}, Normal, Route{"sonnet", "medium"}},
		{"the person's own pick", Options{Kind: "task", Runner: "claude", Level: Light, Model: "fable"}, Light, Route{Model: "fable"}},
		{"a runner without a table", Options{Kind: "task", Runner: "codex"}, Normal, Route{}},
	} {
		k, _ := KindByID(c.o.Kind)
		if r, err := m.route(k, &c.o); err != nil || r != c.want || c.o.Level != c.level {
			t.Errorf("%s: %+v %s %v", c.name, r, c.o.Level, err)
		}
	}
	for _, bad := range []Options{{Kind: "task", Runner: "claude", Level: "epic"}, {Kind: "task", Runner: "claude", Model: "--dangerously-skip-permissions"}} {
		if _, err := m.route(Kinds[0], &bad); err == nil {
			t.Errorf("%+v was fine", bad)
		}
	}
	if harder(Light) != Normal || harder(Normal) != Heavy || harder(Heavy) != Heavy {
		t.Error("harder is not one up")
	}
}

func TestAPersonChangesTheModels(t *testing.T) {
	m, _ := shiftManager(t, "true")
	mine := map[string]Route{Light: {"sonnet", "low"}, Normal: {}}
	if err := m.SetRoutes("claude", mine); err != nil {
		t.Fatal(err)
	}
	if all, err := m.Routes(); err != nil || !reflect.DeepEqual(all["claude"], mine) {
		t.Fatalf("%+v %v", all, err)
	}
	o := Options{Kind: "task", Runner: "claude"} // nothing filled in, so nothing is passed on
	if r, err := m.route(Kinds[0], &o); err != nil || r != (Route{}) {
		t.Fatalf("%+v %v", r, err)
	}
	for name, err := range map[string]error{
		"a flag":       m.SetRoutes("claude", map[string]Route{Light: {Model: "-x"}}),
		"no such work": m.SetRoutes("claude", map[string]Route{"epic": {}}),
		"no such tool": m.SetRoutes("nobody", mine),
		"no effort":    m.SetRoutes("claude", map[string]Route{Light: {Effort: "heroic"}}),
	} {
		if err == nil {
			t.Errorf("%s was fine", name)
		}
	}
	if err := m.SetRoutes("claude", nil); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.Routes(); all["claude"][Light].Model != "haiku" {
		t.Fatalf("%+v", all)
	}
	_ = os.WriteFile(m.routesFile(), []byte("{"), 0o600)
	if _, err := m.Start(Options{Kind: "task", Runner: "fake", Prompt: "x"}, ""); err == nil || !strings.Contains(err.Error(), "models.json") {
		t.Fatal(err)
	}
}

func TestTheModelReachesTheRunner(t *testing.T) {
	k, _ := KindByID("task")
	c, err := command(Runner{ID: "claude"}, k, Options{}, Route{"haiku", "medium"}, nil, nil)
	if line := strings.Join(c.Args, " "); err != nil || !strings.Contains(line, "--model haiku --effort medium") {
		t.Fatal(line, err)
	}
	c, err = command(Runner{ID: "codex"}, k, Options{}, Route{"some-model", "medium"}, nil, nil)
	if line := strings.Join(c.Args, " "); err != nil || !strings.Contains(line, "--model some-model") || strings.Contains(line, "effort") {
		t.Fatal(line, err)
	}
	c, err = command(Runner{ID: "mine", Command: []string{"mine"}}, k, Options{Level: Light}, Route{Model: "tiny"}, nil, nil)
	if err != nil || !slices.Contains(c.Env, "STYR_LEVEL=light") || !slices.Contains(c.Env, "STYR_MODEL=tiny") {
		t.Fatal(c.Env, err)
	}
}

func TestTheCoordinatorSaysHowHardItIs(t *testing.T) {
	m, usage := shiftManager(t, `if [ $STYR_KIND = coordinator ]; then echo '{"summary":"","jobs":[
{"title":"typo","kind":"task","level":"light","prompt":"p"},{"title":"locks","kind":"task","level":"heavy","prompt":"p"},{"title":"odd","kind":"task","level":"epic","prompt":"p"}]}'
else touch "$STYR_CONFIG_DIR/level.$STYR_LEVEL"; sleep 20; fi
`)
	usage(10, in(time.Hour))
	begin(t, m, 100)
	eventually(t, "one job for each level", func() bool {
		n, _ := filepath.Glob(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "level.*"))
		return len(n) == 3
	})
	got := map[string]string{}
	for _, r := range m.List() {
		if r.Kind == "task" {
			got[strings.SplitN(r.Prompt, "\n", 2)[0]] = r.Level
		}
	}
	if want := map[string]string{"typo": Light, "locks": Heavy, "odd": Normal}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}
