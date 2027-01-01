package server

import (
	"net/http"

	"github.com/pynezz/styr/internal/agent"
)

func (s *Server) levelRoutes(get, write func(string, handler)) {
	get("/api/models", func(*http.Request) (any, error) {
		routes, err := s.Agents.Routes()
		return map[string]any{"routes": routes, "scores": s.Agents.Scores()}, err
	})
	write("PUT /api/models", func(r *http.Request) (any, error) {
		in, err := body[struct {
			Runner string                 `json:"runner"`
			Levels map[string]agent.Route `json:"levels"` // none for the defaults
		}](r)
		if err != nil {
			return nil, err
		}
		return nil, s.Agents.SetRoutes(in.Runner, in.Levels)
	})
}
