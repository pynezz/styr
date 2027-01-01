package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

func TestModelsForEachLevel(t *testing.T) {
	_, h := newServer(t)
	if m := getState(t, h).Models["claude"]; m[agent.Light].Model != "haiku" {
		t.Fatalf("%+v", m)
	}
	if w := call(h, "PUT", "/api/models", `{"runner":"fake","levels":{"light":{"model":"tiny"}}}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := call(h, "PUT", "/api/models", `{"runner":"fake","levels":{"light":{"model":"--flag"}}}`); w.Code == 200 {
		t.Fatal("that is not a model")
	}
	var out struct {
		Routes map[string]map[string]agent.Route
		Scores []agent.Tally
	}
	w := call(h, "GET", "/api/models", "")
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Routes["fake"][agent.Light].Model != "tiny" || out.Scores == nil {
		t.Fatal(w.Body, err)
	}
}

func TestWhoPicksALevelKnowsIfThereAreTests(t *testing.T) {
	s, h := newServer(t)
	script(t, map[string]string{"coordinator": "true"})
	ask := func() string {
		post(t, s, h, "/api/runs", `{"kind":"coordinator","runner":"fake"}`)
		return told(t, "coordinator")
	}
	if p := ask(); !strings.Contains(p, "take the higher one") {
		t.Fatal(p)
	}
	onHost(t, h, "true")
	if p := ask(); !strings.Contains(p, "take the lower one") {
		t.Fatal(p)
	}
}
