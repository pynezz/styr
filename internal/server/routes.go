package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/guard"
)

type termView struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Scope string `json:"scope"`
	Kind  string `json:"kind"`
	From  string `json:"from"`
}

func (s *Server) findings(mode string) ([]guard.Finding, error) {
	var f []guard.Finding
	var err error
	switch mode {
	case "staged":
		f, err = s.Store.Staged()
	case "all":
		f, err = s.Store.All()
	default:
		return nil, errors.New("mode must be staged or all")
	}
	if f == nil {
		f = []guard.Finding{}
	}
	if len(f) > 500 {
		f = f[:500]
	}
	return f, err
}

func (s *Server) guardRoutes(get, write func(string, handler)) {
	get("/api/guard", func(*http.Request) (any, error) {
		terms, err := s.Store.Terms()
		if err != nil {
			return nil, err
		}
		// Values never leave the process: the browser gets labels only.
		views := []termView{}
		for _, t := range terms {
			kind := "text"
			if t.Regex {
				kind = "pattern"
			}
			views = append(views, termView{t.ID, t.Label, t.Scope, kind, t.Origin})
		}
		allows, err := s.Store.Allows()
		if err != nil {
			return nil, err
		}
		if allows == nil {
			allows = []guard.Allow{}
		}
		hooks, err := s.Store.Hooks()
		return map[string]any{"terms": views, "allows": allows, "hooks": hooks, "path": s.Store.Path(), "global_path": s.Store.GlobalPath()}, err
	})
	get("/api/guard/findings", func(r *http.Request) (any, error) {
		f, err := s.findings(r.URL.Query().Get("mode"))
		return map[string]any{"findings": f}, err
	})
	write("POST /api/guard/terms", func(r *http.Request) (any, error) {
		in, err := body[struct {
			Value  string `json:"value"`
			Label  string `json:"label"`
			Regex  bool   `json:"regex"`
			Case   bool   `json:"case_sensitive"`
			Word   bool   `json:"whole_word"`
			Global bool   `json:"global"`
		}](r)
		if err != nil {
			return nil, err
		}
		t, err := s.Store.Add(guard.Term{Value: in.Value, Label: in.Label, Regex: in.Regex, Case: in.Case, Word: in.Word}, in.Global)
		return map[string]string{"id": t.ID, "label": t.Label}, err
	})
	write("DELETE /api/guard/terms/{id}", func(r *http.Request) (any, error) { return nil, s.Store.Delete(r.PathValue("id")) })
	write("DELETE /api/guard/allows/{key}", func(r *http.Request) (any, error) { return nil, s.Store.Revoke(r.PathValue("key")) })
	write("POST /api/guard/resolve", func(r *http.Request) (any, error) {
		in, err := body[struct {
			ID     string `json:"id"`
			Mode   string `json:"mode"`
			Action string `json:"action"`
			Note   string `json:"note"`
		}](r)
		if err != nil {
			return nil, err
		}
		found, err := s.findings(in.Mode)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			if f.ID != in.ID {
				continue
			}
			switch in.Action {
			case "allow":
				return nil, s.Store.AllowFinding(f, false, in.Note)
			case "allow-file":
				return nil, s.Store.AllowFinding(f, true, in.Note)
			default:
				_, err := s.Store.Fix(f, in.Action)
				return nil, err
			}
		}
		return nil, errors.New("that finding is gone, scan again")
	})
	write("POST /api/guard/install", func(*http.Request) (any, error) { return nil, s.Store.Install(s.Bin) })
}

// context gathers what the coordinator and task runs need to know.
func (s *Server) context(o agent.Options) (string, error) {
	return Context(s.Repo, s.Agents, o)
}

func (s *Server) agentRoutes(get, write func(string, handler)) {
	write("POST /api/runs", func(r *http.Request) (any, error) {
		o, err := body[agent.Options](r)
		if err != nil {
			return nil, err
		}
		extra, err := s.context(o)
		if err != nil {
			return nil, err
		}
		return s.Agents.Start(o, s.Store.Redact(extra))
	})
	write("PUT /api/tests", func(r *http.Request) (any, error) {
		in, err := body[agent.Recipe](r)
		if err != nil {
			return nil, err
		}
		return nil, s.Agents.SetRecipe(in)
	})
	get("/api/runs/{id}", func(r *http.Request) (any, error) {
		run, err := s.Agents.Get(r.PathValue("id"))
		if err != nil {
			return nil, notFound{err}
		}
		ev, err := s.Agents.Events(run.ID, atoi(r.URL.Query().Get("from")))
		return map[string]any{"run": run, "events": ev}, err
	})
	get("/api/runs/{id}/diff", func(r *http.Request) (any, error) {
		d, err := s.Agents.Diff(r.PathValue("id"))
		return map[string]string{"text": d}, err
	})
	write("POST /api/runs/{id}/{action}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		switch r.PathValue("action") {
		case "stop":
			return nil, s.Agents.Stop(id)
		case "merge":
			return nil, s.Agents.Merge(id)
		case "merge-untested":
			return nil, s.Agents.MergeUntested(id)
		case "discard":
			return nil, s.Agents.Discard(id)
		case "redo":
			run, err := s.Agents.Get(id)
			if err != nil {
				return nil, notFound{err}
			}
			extra, err := s.context(run.Options)
			if err != nil {
				extra = "" // the task may be gone by now, the job is still there
			}
			return s.Agents.Redo(id, s.Store.Redact(extra))
		}
		return nil, fmt.Errorf("unknown action")
	})
}
