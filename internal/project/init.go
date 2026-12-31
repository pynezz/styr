package project

import (
	"embed"
	"os"
	"path/filepath"
	"strings"

	"github.com/pynezz/styr/internal/gitx"
)

//go:embed templates
var templates embed.FS

var scaffold = []string{"README.md", "AGENTS.md", "CHANGELOG.md", "SECURITY.md", "PLAN.md"}

var ignoreLines = []string{".env", ".env.*", "!.env.example"}

// Missing lists the standard files the project does not have yet.
func Missing(r *gitx.Repo) []string {
	out := []string{}
	for _, f := range scaffold {
		if !exists(r, f) {
			out = append(out, f)
		}
	}
	return out
}

func exists(r *gitx.Repo, name string) bool {
	alts := []string{name, strings.ToLower(name), "docs/" + name, ".github/" + name}
	if name == "AGENTS.md" {
		alts = append(alts, "CLAUDE.md")
	}
	if name == "PLAN.md" {
		alts = append(alts, "ROADMAP.md")
	}
	for _, a := range alts {
		if _, err := os.Lstat(filepath.Join(r.Dir, a)); err == nil {
			return true
		}
	}
	return false
}

// Sentences in the templates that the project's purpose replaces.
var placeholders = map[string]string{
	"README.md": "One paragraph on what this project is and who it is for.",
	"AGENTS.md": "What this project does and where the important code lives.",
	"PLAN.md":   "What done looks like.",
}

func render(file, name, purpose string) (string, error) {
	b, err := templates.ReadFile("templates/" + file)
	if err != nil {
		return "", err
	}
	s := string(b)
	// The name goes in first, so a purpose containing {{NAME}} is left alone.
	s = strings.ReplaceAll(s, "{{NAME}}", name)
	if p := placeholders[file]; p != "" && purpose != "" {
		s = strings.Replace(s, p, purpose, 1)
	}
	return s, nil
}

func boardConfig(name string) string {
	return "project_name: " + quoteYAML(name) + "\ndefault_status: 'To Do'\nstatuses: ['To Do', 'In Progress', 'Done']\nlabels: []\ndate_format: yyyy-mm-dd hh:mm\ntask_prefix: 'task'\n"
}

// Init adds what is missing and never touches what is there. It returns the
// paths it created or extended.
func Init(r *gitx.Repo) ([]string, error) { return initAs(r, filepath.Base(r.Dir), "") }

func initAs(r *gitx.Repo, name, purpose string) ([]string, error) {
	done := []string{}
	create := func(rel string, body []byte) error {
		full, err := r.SafePath(rel)
		if err != nil {
			return nil // a dangling link: leave it alone
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if os.IsExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer f.Close()
		done = append(done, rel)
		_, err = f.Write(body)
		return err
	}
	for _, n := range Missing(r) {
		s, err := render(n, name, purpose)
		if err != nil {
			return done, err
		}
		if err := create(n, []byte(s)); err != nil {
			return done, err
		}
	}
	dir := BacklogDir(r)
	if _, err := os.Stat(filepath.Join(r.Dir, "backlog.config.yml")); err != nil {
		if err := create(dir+"/config.yml", []byte(boardConfig(name))); err != nil {
			return done, err
		}
	}
	// Claude Code reads CLAUDE.md; import AGENTS.md so there is one source.
	if _, err := os.Lstat(filepath.Join(r.Dir, "CLAUDE.md")); os.IsNotExist(err) {
		if _, err := os.Stat(filepath.Join(r.Dir, "AGENTS.md")); err == nil {
			if err := create("CLAUDE.md", []byte("@AGENTS.md\n")); err != nil {
				return done, err
			}
		}
	}
	changed, err := ensureIgnored(r)
	if changed {
		done = append(done, ".gitignore")
	}
	return done, err
}

func ensureIgnored(r *gitx.Repo) (bool, error) {
	full, err := r.SafePath(".gitignore")
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(full)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var add []string
	for _, l := range ignoreLines {
		if !have[l] {
			add = append(add, l)
		}
	}
	if len(add) == 0 {
		return false, nil
	}
	s := string(b)
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	if s != "" {
		s += "\n"
	}
	s += "# local secrets\n" + strings.Join(add, "\n") + "\n"
	return true, gitx.WriteFile(full, []byte(s), 0o644)
}
