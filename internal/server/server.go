// Package server is the local web interface. It binds to loopback and still
// treats every request as hostile: a page open in the same browser can reach
// localhost, and this API can change files and start processes.
package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
	"github.com/pynezz/styr/internal/supply"
)

//go:embed web
var web embed.FS

// Server serves one repository.
type Server struct {
	Repo    *gitx.Repo
	Store   *guard.Store
	Agents  *agent.Manager
	Token   string
	Version string
	Bin     string // path used in git hooks

	writes  sync.Mutex  // one mutating request at a time
	waiting atomic.Bool // no repository yet, see NewWaiting
	dir     string
}

// NewToken returns a fresh session token.
func NewToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

type handler func(r *http.Request) (any, error)

type notFound struct{ error }

func body[T any](r *http.Request) (T, error) {
	var v T
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return v, errors.New("bad request: " + err.Error())
	}
	return v, nil
}

func (s *Server) cookieName(r *http.Request) string {
	// Cookies are not separated by port, so each instance gets its own name.
	_, port, _ := net.SplitHostPort(r.Host)
	return "styr_" + port
}

func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func loopbackHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) guardRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// DNS rebinding: a hostile name that resolves to 127.0.0.1.
		if !loopbackHost(r.Host) {
			http.Error(w, "styr only answers to localhost", http.StatusForbidden)
			return
		}
		if t := r.URL.Query().Get("token"); t != "" && r.Method == http.MethodGet && r.URL.Path == "/" && equal(t, s.Token) {
			http.SetCookie(w, &http.Cookie{Name: s.cookieName(r), Value: s.Token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			c, err := r.Cookie(s.cookieName(r))
			if err != nil || !equal(c.Value, s.Token) {
				http.Error(w, `{"error":"Open the link that styr printed in your terminal."}`, http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodGet {
				// A custom header forces a preflight, which we never grant.
				origin := r.Header.Get("Origin")
				if r.Header.Get("X-Styr") != "1" || (origin != "" && origin != "http://"+r.Host) {
					http.Error(w, `{"error":"cross-site request refused"}`, http.StatusForbidden)
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
			}
			if s.waiting.Load() && r.URL.Path != "/api/state" && r.URL.Path != "/api/start" {
				reply(w, nil, errors.New("start the project first"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		code := http.StatusBadRequest
		var nf notFound
		if errors.As(err, &nf) {
			code = http.StatusNotFound
		}
		w.WriteHeader(code)
		v = map[string]string{"error": err.Error()}
	}
	if v == nil {
		v = map[string]bool{"ok": true}
	}
	_ = json.NewEncoder(w).Encode(v)
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	get := func(p string, f handler) {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) { v, err := f(r); reply(w, v, err) })
	}
	write := func(p string, f handler) {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			s.writes.Lock()
			defer s.writes.Unlock()
			v, err := f(r)
			reply(w, v, err)
		})
	}
	s.startRoutes(get, write)
	s.projectRoutes(get, write)
	s.guardRoutes(get, write)
	s.agentRoutes(get, write)
	s.ideaRoutes(write)
	s.shiftRoutes(get, write)
	s.levelRoutes(get, write)
	static, err := fs.Sub(web, "web")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(static))
	return s.guardRequests(mux)
}

// State is everything the overview needs.
type State struct {
	Name      string            `json:"name"`
	Path      string            `json:"path"`
	Version   string            `json:"version"`
	Branch    string            `json:"branch"`
	Head      string            `json:"head"`
	Dirty     []string          `json:"dirty"`
	Board     project.Board     `json:"board"`
	Docs      []project.Doc     `json:"docs"`
	Releases  []project.Release `json:"releases"`
	Changelog string            `json:"changelog"`
	Commits   []project.Commit  `json:"commits"`
	Activity  []int             `json:"activity"`
	Missing   []string          `json:"missing"`
	Hooks     guard.HookStatus  `json:"hooks"`
	Staged    int               `json:"staged_findings"`
	Runs      []agent.Run       `json:"runs"`
	Runners   []agent.Runner    `json:"runners"`
	Kinds     []agent.Kind      `json:"kinds"`
	Fresh     bool              `json:"fresh"`     // nobody has said what this is yet
	Waiting   bool              `json:"waiting"`   // there is no repository yet
	Subfolder bool              `json:"subfolder"` // the project gets its own folder in Path
	Code      bool              `json:"code"`
	Tests     *agent.Recipe     `json:"tests"`     // what has to pass before a merge
	Suggested agent.Recipe      `json:"suggested"` // what that could be

	Questions []project.Question `json:"questions"` // what the plan leaves open
	Ideas     []agent.Idea       `json:"ideas"`
	Shift     *agent.Shift       `json:"shift"`   // work that goes on by itself, now or last time
	Metered   []string           `json:"metered"` // runners that can tell how much of the plan is used

	Models map[string]map[string]agent.Route `json:"models"` // what each level means, by runner
}

func (s *Server) state() (State, error) {
	if s.waiting.Load() {
		return s.waitingState(), nil
	}
	r := s.Repo
	ideas := s.Agents.Ideas() // before the runs, so that the run of each one is in there
	runs := s.Agents.List()
	s.Agents.Check(runs)
	st := State{Name: project.Name(r), Fresh: project.Fresh(r), Path: tilde(r.Dir), Version: s.Version, Branch: r.Branch(), Dirty: []string{},
		Runs: runs, Runners: agent.Runners(s.Agents.ConfigDir()), Kinds: agent.Kinds, Missing: project.Missing(r),
		Questions: s.questions(), Ideas: ideas, Shift: s.Agents.Shift(), Metered: s.Agents.Metered()}
	// If that file is broken, starting a job says so. The page still works.
	st.Models, _ = s.Agents.Routes()
	st.Head, _ = r.Line("rev-parse", "-q", "--verify", "HEAD")
	files, err := r.Files()
	if err != nil {
		return st, err
	}
	if st.Board, err = project.ReadBoard(r); err != nil {
		return st, err
	}
	st.Docs = project.Docs(r, files)
	st.Code = project.HasCode(files)
	if st.Tests, err = s.Agents.Recipe(); err != nil {
		return st, err
	}
	st.Suggested = agent.Suggest(r, files)
	st.Changelog, st.Releases = project.Changelog(r)
	if st.Commits, err = project.Commits(r, 100); err != nil {
		return st, err
	}
	st.Activity = project.Activity(r, 84)
	changes, err := r.Bytes("status", "--porcelain", "-z", "--untracked-files=normal")
	if err != nil {
		return st, err
	}
	parts := strings.Split(string(changes), "\x00")
	for i := 0; i < len(parts); i++ {
		if len(parts[i]) < 4 {
			continue
		}
		st.Dirty = append(st.Dirty, parts[i])
		if parts[i][0] == 'R' || parts[i][0] == 'C' {
			i++ // the next field is the old name
		}
	}
	if st.Hooks, err = s.Store.Hooks(); err != nil {
		return st, err
	}
	found, err := s.Store.Staged()
	if err != nil {
		return st, err
	}
	st.Staged = len(found)
	return st, nil
}

var hashRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func version(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

func (s *Server) markdown(rel string) (string, []byte, error) {
	if !strings.EqualFold(path.Ext(rel), ".md") {
		return "", nil, errors.New("only Markdown files can be opened here")
	}
	full, err := s.Repo.SafePath(rel)
	if err != nil {
		return "", nil, err
	}
	f, err := os.Open(full)
	if err != nil {
		return "", nil, notFound{errors.New("no such file")}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err == nil && len(b) > 1<<20 {
		err = errors.New("file is too large to edit here")
	}
	return full, b, err
}

func (s *Server) inventory() ([]string, supply.Inventory, error) {
	files, err := s.Repo.Files()
	if err != nil {
		return nil, supply.Inventory{}, err
	}
	return files, supply.Collect(s.Repo, files), nil
}

func (s *Server) projectRoutes(get, write func(string, handler)) {
	get("/api/state", func(*http.Request) (any, error) { return s.state() })
	get("/api/doc", func(r *http.Request) (any, error) {
		p := r.URL.Query().Get("path")
		_, b, err := s.markdown(p)
		if err != nil {
			return nil, err
		}
		return map[string]string{"path": p, "content": string(b), "version": version(b)}, nil
	})
	write("PUT /api/doc", func(r *http.Request) (any, error) {
		in, err := body[struct {
			Path    string `json:"path"`
			Content string `json:"content"`
			Version string `json:"version"`
		}](r)
		if err != nil {
			return nil, err
		}
		full, old, err := s.markdown(in.Path)
		if err != nil {
			return nil, err
		}
		if version(old) != in.Version {
			return nil, errors.New("the file changed on disk since you opened it; reload and apply your edit again")
		}
		if err := gitx.WriteFile(full, []byte(in.Content), 0o644); err != nil {
			return nil, err
		}
		return map[string]string{"version": version([]byte(in.Content))}, nil
	})
	write("POST /api/tasks", func(r *http.Request) (any, error) {
		in, err := body[project.NewTask](r)
		if err != nil {
			return nil, err
		}
		return project.CreateTask(s.Repo, in)
	})
	write("POST /api/tasks/renumber", func(r *http.Request) (any, error) {
		in, err := body[struct {
			Path string `json:"path"`
		}](r)
		if err != nil {
			return nil, err
		}
		return project.Renumber(s.Repo, in.Path)
	})
	write("PATCH /api/tasks/{id}", func(r *http.Request) (any, error) {
		in, err := body[project.Patch](r)
		if err != nil {
			return nil, err
		}
		return project.UpdateTask(s.Repo, r.PathValue("id"), in)
	})
	write("POST /api/init", func(*http.Request) (any, error) {
		made, err := project.Init(s.Repo)
		return map[string]any{"created": made}, err
	})
	get("/api/commit/{hash}", func(r *http.Request) (any, error) {
		h := r.PathValue("hash")
		if !hashRe.MatchString(h) {
			return nil, errors.New("bad hash")
		}
		b, err := s.Repo.Bytes("show", "--no-color", "--no-ext-diff", "--no-textconv", "--stat", "--patch", "--format=medium", h, "--")
		if err != nil {
			return nil, notFound{err}
		}
		if len(b) > 400_000 {
			b = append(b[:400_000], "\n… truncated"...)
		}
		return map[string]string{"text": s.Store.Redact(string(b))}, nil
	})
	get("/api/supply", func(*http.Request) (any, error) {
		files, inv, err := s.inventory()
		if err != nil {
			return nil, err
		}
		return map[string]any{"inventory": inv, "languages": supply.Languages(s.Repo, files)}, nil
	})
	get("/api/facts", func(*http.Request) (any, error) {
		files, inv, err := s.inventory()
		if err != nil {
			return nil, err
		}
		return map[string]string{"markdown": supply.FactSheet(s.Repo, files, inv)}, nil
	})
	get("/api/sbom", func(*http.Request) (any, error) {
		_, inv, err := s.inventory()
		if err != nil {
			return nil, err
		}
		b, err := supply.CycloneDX(s.Repo, inv, s.Version)
		return json.RawMessage(b), err
	})
	write("POST /api/audit", func(*http.Request) (any, error) {
		files, inv, err := s.inventory()
		if err != nil {
			return nil, err
		}
		return map[string]any{"issues": supply.Audit(s.Repo, files, inv)}, nil
	})
	write("POST /api/vulns", func(r *http.Request) (any, error) {
		_, inv, err := s.inventory()
		if err != nil {
			return nil, err
		}
		v, err := supply.Vulns(r.Context(), inv.Components)
		return map[string]any{"vulns": v, "checked": len(inv.Components)}, err
	})
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return max(n, 0) }
