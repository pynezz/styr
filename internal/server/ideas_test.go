package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

// script makes the fake agent do something for each kind of job. What it was
// told ends up in a file per kind.
func script(t *testing.T, kinds map[string]string) {
	t.Helper()
	s := "#!/bin/sh\ncat > \"$STYR_CONFIG_DIR/$STYR_KIND.prompt\"\ncase $STYR_KIND in\n"
	for k, v := range kinds {
		s += k + ")\n" + v + "\n;;\n"
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "fake.sh"), []byte(s+"esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func told(t *testing.T, kind string) string {
	return read(t, os.Getenv("STYR_CONFIG_DIR"), kind+".prompt")
}

func say(needs, title, job string) string {
	b, _ := json.Marshal(map[string]string{"needs": needs, "title": title, "text": "Because.", "level": "light", "job": job})
	return "cat <<'X'\nLet me see {\"a\": 1}.\n\n```json\n" + string(b) + "\n```\nX"
}

func post(t *testing.T, s *Server, h http.Handler, path, body string) {
	t.Helper()
	if w := call(h, "POST", path, body); w.Code != 200 {
		t.Fatalf("%s: %s", path, w.Body)
	}
	s.Agents.Wait()
}

func onlyIdea(t *testing.T, h http.Handler) agent.Idea {
	t.Helper()
	st := getState(t, h)
	if len(st.Ideas) != 1 {
		t.Fatalf("%+v", st.Ideas)
	}
	return st.Ideas[0]
}

const fake = `{"runner":"fake"}`

func TestASuggestionThatNeedsAChangeGetsOne(t *testing.T) {
	s, h := newServer(t)
	script(t, map[string]string{"check": say("change", "Dark mode", "Add dark.css."), "task": "echo hi > dark.css"})
	post(t, s, h, "/api/ideas", `{"runner":"fake","text":"It hurts my eyes\nat night"}`)
	i := onlyIdea(t, h)
	if i.Status != agent.Doing || i.Title != "Dark mode" || i.Text != "It hurts my eyes\nat night" || i.Why != "Because." {
		t.Fatalf("%+v", i)
	}
	run, err := s.Agents.Get(i.Run)
	if err != nil || run.Status != agent.Review || run.Kind != "task" || run.Level != agent.Light || !strings.HasPrefix(run.Prompt, "Dark mode\n") {
		t.Fatalf("%+v %v", run, err)
	}
	for kind, want := range map[string]string{"check": "It hurts my eyes", "task": "> It hurts my eyes\n> at night\n\nAn agent looked into it:\n\nAdd dark.css."} {
		if p := told(t, kind); !strings.Contains(p, want) {
			t.Errorf("%s: %s", kind, p)
		}
	}
	if w := call(h, "POST", "/api/ideas/"+i.ID+"/accept", fake); w.Code == 200 {
		t.Fatal("two agents for one suggestion")
	}
	// Throwing the result away is not the same as throwing the idea away.
	post(t, s, h, "/api/runs/"+i.Run+"/discard", "{}")
	if i = onlyIdea(t, h); i.Status != agent.Awaiting || i.Run != "" {
		t.Fatalf("%+v", i)
	}
	post(t, s, h, "/api/ideas/"+i.ID+"/accept", fake)
	i = onlyIdea(t, h)
	post(t, s, h, "/api/runs/"+i.Run+"/merge", "{}")
	post(t, s, h, "/api/runs/"+i.Run+"/discard", "{}")
	if i = onlyIdea(t, h); i.Status != agent.Doing {
		t.Fatalf("it is done, also when the run is tidied away: %+v", i)
	}
}

func TestContextGoesIntoTheNextRunOnce(t *testing.T) {
	s, h := newServer(t)
	script(t, map[string]string{"check": say("context", "Slow phones", "Mind the size."), "task": "if [ -e \"$STYR_CONFIG_DIR/fail\" ]; then exit 1; fi"})
	post(t, s, h, "/api/ideas", `{"runner":"fake","text":"Most people are on slow phones"}`)
	i := onlyIdea(t, h)
	if i.Status != agent.Noted || i.Run != "" {
		t.Fatalf("%+v", i)
	}
	if runs := getState(t, h).Runs; len(runs) != 1 {
		t.Fatalf("nothing else should have started: %+v", runs)
	}
	job := func(kind string) string {
		post(t, s, h, "/api/runs", `{"kind":"`+kind+`","runner":"fake","prompt":"do it"}`)
		return told(t, kind)
	}
	const want = "Most people are on slow phones"
	if strings.Contains(job("research"), want) || onlyIdea(t, h).Run != "" {
		t.Fatal("a job that changes nothing should leave it for the next one")
	}
	if !strings.Contains(job("coordinator"), want) || onlyIdea(t, h).Run != "" {
		t.Fatal("the coordinator should know, and leave it for the next one")
	}
	flag := filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "fail")
	_ = os.WriteFile(flag, nil, 0o600)
	if !strings.Contains(job("task"), want) || onlyIdea(t, h).Run != "" {
		t.Fatal("a run that failed did nothing with it")
	}
	_ = os.Remove(flag)
	if !strings.Contains(job("task"), want) || onlyIdea(t, h).Run == "" {
		t.Fatal("the next agent was not told")
	}
	if strings.Contains(job("task"), want) {
		t.Fatal("told twice")
	}
}

func TestAPersonDecidesAboutAnAgentsSuggestion(t *testing.T) {
	s, h := newServer(t)
	script(t, map[string]string{"suggest": say("change", "Write tests", "Write some."), "task": "echo hi > t.txt"})
	post(t, s, h, "/api/ideas/ask", fake)
	i := onlyIdea(t, h)
	if i.By != agent.Agent || i.Status != agent.Open || i.Title != "Write tests" || i.Text != "Because." {
		t.Fatalf("%+v", i)
	}
	if runs := getState(t, h).Runs; len(runs) != 1 {
		t.Fatalf("nobody said yes yet: %+v", runs)
	}
	for action, want := range map[string]string{"await": agent.Awaiting, "refuse": agent.Refused} {
		post(t, s, h, "/api/ideas/"+i.ID+"/"+action, "{}")
		if got := onlyIdea(t, h).Status; got != want {
			t.Errorf("%s: %s", action, got)
		}
	}
	post(t, s, h, "/api/ideas/"+i.ID+"/refuse", "{}")
	post(t, s, h, "/api/ideas/ask", fake)
	if p := told(t, "suggest"); !strings.Contains(p, "- Write tests (refused)") {
		t.Fatal(p)
	}
	post(t, s, h, "/api/ideas/"+i.ID+"/accept", fake)
	if p := told(t, "task"); !strings.Contains(p, "Write some.") {
		t.Fatal(p)
	}
	post(t, s, h, "/api/ideas/"+i.ID+"/delete", "{}")
	if n := len(getState(t, h).Ideas); n != 1 {
		t.Fatal(n)
	}
}

func TestASuggestionIsNeverLost(t *testing.T) {
	s, h := newServer(t)
	post(t, s, h, "/api/ideas", `{"runner":"nobody","text":"Keep me"}`)
	i := onlyIdea(t, h)
	if i.Status != agent.Open || i.Text != "Keep me" || !strings.Contains(i.Note, "not installed") {
		t.Fatalf("%+v", i)
	}
	for name, sh := range map[string]string{"mumbles": "echo whatever", "fails": "echo no credit; exit 1"} {
		script(t, map[string]string{"check": sh})
		post(t, s, h, "/api/ideas/"+i.ID+"/retry", fake)
		if i = onlyIdea(t, h); i.Status != agent.Open || i.Note == "" || i.Needs != "" {
			t.Errorf("%s: %+v", name, i)
		}
	}
	// So the person decides instead.
	post(t, s, h, "/api/ideas/"+i.ID+"/context", fake)
	if i = onlyIdea(t, h); i.Status != agent.Noted || i.Note != "" {
		t.Fatalf("%+v", i)
	}
	if w := call(h, "POST", "/api/ideas", `{"runner":"fake","text":"  "}`); w.Code == 200 {
		t.Fatal("empty")
	}
	for _, id := range []string{"..%2F..%2Ftests", "0123456789ab"} {
		if w := call(h, "POST", "/api/ideas/"+id+"/delete", "{}"); w.Code == 200 {
			t.Errorf("deleted %s", id)
		}
	}
}

func TestSuggestionsKeepPrivateTermsOut(t *testing.T) {
	s, h := newServer(t)
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname","label":"client"}`)
	_ = os.WriteFile(filepath.Join(s.Repo.Dir, "PLAN.md"), []byte("## Open questions\n\n- Is topsecretname in? Default: topsecretname is\n"), 0o644)
	script(t, map[string]string{"check": say("context", "For topsecretname", "topsecretname"), "answers": "true"})
	post(t, s, h, "/api/ideas", `{"runner":"fake","text":"Call topsecretname"}`)
	post(t, s, h, "/api/answers", `{"runner":"fake","answers":[{"question":"Is [private:client] in?","answer":"topsecretname"}]}`)
	if b := call(h, "GET", "/api/state", "").Body.String(); strings.Contains(b, "topsecretname") || !strings.Contains(b, "Call [private:client]") {
		t.Fatal(b)
	}
	if p := told(t, "check") + told(t, "answers"); strings.Contains(p, "topsecretname") {
		t.Fatal(p)
	}
}

func TestAnswersFinishTheSetup(t *testing.T) {
	s, h, conf := waitingServer(t, `if [ "$STYR_KIND" = setup ]; then
printf '# Plan\n\n- [ ] ship it\n\n## Open questions\n\n- Offline? Default: Yes\n- Name? Default: Kettle\n' > PLAN.md
else
printf '# Plan\n\n- [ ] ship it\n\n## Open questions\n\n- Name? Default: Kettle\n\n## Decisions\n\n- Online only.\n' > PLAN.md
fi
`)
	begin(t, h, `{"name":"x","runner":"fake"}`)
	s.Agents.Wait()
	if q := getState(t, h).Questions; len(q) != 2 || q[0].Text != "Offline?" || q[0].Default != "Yes" {
		t.Fatalf("%+v", q)
	}
	for _, bad := range []string{`[]`, `[{"question":"Offline?","answer":" "}]`, `[{"question":"Made up?","answer":"x"}]`} {
		if w := call(h, "POST", "/api/answers", `{"runner":"fake","answers":`+bad+`}`); w.Code == 200 {
			t.Errorf("%s was accepted", bad)
		}
	}
	post(t, s, h, "/api/answers", `{"runner":"fake","answers":[{"question":"Offline?","answer":"No, online only"}]}`)
	p := read(t, conf, "prompt")
	for _, want := range []string{"- Question: Offline?\n  Assumed until now: Yes\n  Answer: No, online only\n", "The next free number is"} {
		if !strings.Contains(p, want) {
			t.Errorf("the agent was not told %q", want)
		}
	}
	if strings.Contains(p, "Kettle") {
		t.Error("the other question is not its business")
	}
	st := getState(t, h)
	if len(st.Runs) != 2 || st.Runs[0].Status != agent.Merged || st.Runs[1].Status != agent.Merged || len(st.Questions) != 1 || len(st.Dirty) != 0 {
		t.Fatalf("%+v", st)
	}
}
