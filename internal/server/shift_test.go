package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

func TestHandingOverUsage(t *testing.T) {
	s, h := newServer(t)
	conf := os.Getenv("STYR_CONFIG_DIR")
	t.Setenv("PATH", conf+":/usr/bin:/bin") // not the real agents of whoever runs this
	usage := filepath.Join(conf, "usage.json")
	_ = os.WriteFile(usage, []byte(`{"limits":[{"kind":"session","percent":40}]}`), 0o600)
	cfg, _ := json.Marshal(map[string]any{"fake": map[string]any{"name": "Fake", "command": []string{filepath.Join(conf, "fake.sh")}, "usage": []string{"cat", usage}}})
	_ = os.WriteFile(filepath.Join(conf, "runners.json"), cfg, 0o600)
	script(t, map[string]string{"coordinator": `echo '{"summary":"","jobs":[{"title":"One","kind":"task","prompt":"do it"}]}'`, "task": "echo hi > one.txt; sleep 20"})

	var all []agent.Usage
	if w := call(h, "GET", "/api/usage", ""); json.Unmarshal(w.Body.Bytes(), &all) != nil || len(all) != 1 || all[0].Limits[0].Percent != 40 {
		t.Fatal(w.Body)
	}
	for _, bad := range []string{`{"runner":"fake","share":0}`, `{"runner":"nobody","share":50}`} {
		if w := call(h, "POST", "/api/shift", bad); w.Code == 200 {
			t.Errorf("%s was fine", bad)
		}
	}
	if w := call(h, "POST", "/api/shift", `{"runner":"fake","share":50}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if sh := getState(t, h).Shift; sh == nil || sh.Status != agent.Working || sh.Until != 70 {
		t.Fatalf("%+v", sh)
	}
	if w := call(h, "POST", "/api/shift/stop", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	s.Agents.Wait()
	if sh := getState(t, h).Shift; sh.Status != agent.Halted || sh.Ended == 0 {
		t.Fatalf("%+v", sh)
	}
}

func TestProposedJobsKeepPrivateTermsOut(t *testing.T) {
	s, h := newServer(t)
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname","label":"client"}`)
	script(t, map[string]string{"coordinator": `echo '{"summary":"For topsecretname","jobs":[{"title":"topsecretname","kind":"task","prompt":"topsecretname","why":"topsecretname","files":["topsecretname.txt"]}]}'`})
	post(t, s, h, "/api/runs", `{"kind":"coordinator","runner":"fake"}`)
	st := getState(t, h)
	if b, _ := json.Marshal(st); strings.Contains(string(b), "topsecretname") || st.Runs[0].Plan == nil || st.Runs[0].Plan.Jobs[0].Files[0] != "[private:client].txt" {
		t.Fatal(string(b))
	}
}
