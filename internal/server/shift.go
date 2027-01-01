package server

import (
	"net/http"
	"time"

	"github.com/pynezz/styr/internal/agent"
)

// How old the numbers on the page may be. Asking starts a program, and the
// provider does not like being asked all the time either.
const (
	usageAge   = 5 * time.Minute
	usageShift = time.Minute
	usageFresh = 10 * time.Second
)

func (s *Server) shiftRoutes(get, write func(string, handler)) {
	get("/api/usage", func(r *http.Request) (any, error) {
		age := usageAge
		if sh := s.Agents.Shift(); sh != nil && sh.Status == agent.Working {
			age = usageShift
		}
		if r.URL.Query().Get("fresh") != "" {
			age = usageFresh
		}
		out := []agent.Usage{}
		for _, id := range s.Agents.Metered() {
			u, err := s.Agents.Usage(id, age)
			if err != nil {
				continue // uninstalled just now
			}
			u.Problem = s.Store.Redact(u.Problem)
			out = append(out, u)
		}
		return out, nil
	})
	write("POST /api/shift", func(r *http.Request) (any, error) {
		in, err := body[struct {
			agent.Means
			Share int `json:"share"`
		}](r)
		if err != nil {
			return nil, err
		}
		return s.Agents.StartShift(in.Means, in.Share, func(o agent.Options) (string, error) {
			extra, err := s.context(o)
			return s.Store.Redact(extra), err
		})
	})
	write("POST /api/shift/stop", func(*http.Request) (any, error) { return nil, s.Agents.StopShift() })
}
