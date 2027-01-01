package server

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/project"
)

// questions are the ones the plan leaves open, fit for display.
func (s *Server) questions() []project.Question {
	q := project.Questions(s.Repo)
	for i := range q {
		q[i].Text, q[i].Default = s.Store.Redact(q[i].Text), s.Store.Redact(q[i].Default)
	}
	return q
}

type answer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// finishSetup hands the answers to an agent that works them into the project.
func (s *Server) finishSetup(w agent.Means, answers []answer) (agent.Run, error) {
	if len(answers) == 0 {
		return agent.Run{}, errors.New("pick at least one question to answer")
	}
	for _, r := range s.Agents.List() {
		if k := r.Kind; (k == agent.Setup || k == agent.Answers) && active(r) {
			return agent.Run{}, errors.New("the setup is still going on, see run " + r.ID)
		}
	}
	open := s.questions()
	var p strings.Builder
	p.WriteString("Finish the setup with these answers\n")
	for _, a := range answers {
		i := slices.IndexFunc(open, func(q project.Question) bool { return q.Text == a.Question })
		if i < 0 {
			return agent.Run{}, errors.New("the plan has changed in the meantime, and this is no longer a question in it: " + a.Question)
		}
		text := strings.Join(strings.Fields(a.Answer), " ")
		if text == "" {
			return agent.Run{}, errors.New("this one has no answer yet: " + a.Question)
		}
		if len(text) > 2000 {
			return agent.Run{}, errors.New("keep an answer under 2000 characters")
		}
		fmt.Fprintf(&p, "\n- Question: %s\n", open[i].Text)
		if d := open[i].Default; d != "" && d != text {
			fmt.Fprintf(&p, "  Assumed until now: %s\n", d)
		}
		fmt.Fprintf(&p, "  Answer: %s\n", s.Store.Redact(text))
	}
	o := agent.Options{Kind: agent.Answers, Runner: w.Runner, Model: w.Model, Prompt: p.String()}
	extra, err := s.context(o)
	if err != nil {
		return agent.Run{}, err
	}
	return s.Agents.Start(o, s.Store.Redact(extra))
}

// about is what an agent that checks or makes a suggestion should know.
func (s *Server) about(kind string) (string, error) {
	extra, err := s.context(agent.Options{Kind: kind})
	return s.Store.Redact(extra), err
}

func (s *Server) ideaRoutes(write func(string, handler)) {
	write("POST /api/answers", func(r *http.Request) (any, error) {
		in, err := body[struct {
			agent.Means
			Answers []answer `json:"answers"`
		}](r)
		if err != nil {
			return nil, err
		}
		return s.finishSetup(in.Means, in.Answers)
	})
	write("POST /api/ideas", func(r *http.Request) (any, error) {
		in, err := body[struct {
			agent.Means
			Text string `json:"text"`
		}](r)
		if err != nil {
			return nil, err
		}
		extra, err := s.about(agent.CheckIdea)
		if err != nil {
			return nil, err
		}
		return s.Agents.AddIdea(s.Store.Redact(in.Text), in.Means, extra)
	})
	write("POST /api/ideas/ask", func(r *http.Request) (any, error) {
		in, err := body[agent.Means](r)
		if err != nil {
			return nil, err
		}
		extra, err := s.about(agent.SuggestOne)
		if err != nil {
			return nil, err
		}
		return s.Agents.AskIdea(in, extra)
	})
	write("POST /api/ideas/{id}/{action}", func(r *http.Request) (any, error) {
		in, err := body[agent.Means](r)
		if err != nil {
			return nil, err
		}
		extra := ""
		if r.PathValue("action") == "retry" {
			if extra, err = s.about(agent.SuggestOne); err != nil {
				return nil, err
			}
		}
		return nil, s.Agents.Decide(r.PathValue("id"), r.PathValue("action"), in, extra)
	})
}
