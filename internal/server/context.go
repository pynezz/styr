package server

import (
	"fmt"
	"strings"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/project"
)

// Context writes the project facts a run needs into its prompt.
func Context(r *gitx.Repo, m *agent.Manager, o agent.Options) (string, error) {
	if o.Kind == agent.Setup {
		guide, err := project.TaskGuide(r)
		return "## Task files\n\n" + guide, err
	}
	if o.TaskID == "" && o.Kind != "coordinator" {
		return "", nil
	}
	board, err := project.ReadBoard(r)
	if err != nil {
		return "", err
	}
	var s strings.Builder
	if o.TaskID != "" {
		t, err := board.One(o.TaskID)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&s, "## Task %s: %s\n\nFile: %s. Tick its acceptance criteria as you meet them.\n\n%s\n", t.ID, t.Title, t.Path, t.Body)
	}
	if o.Kind == "coordinator" {
		s.WriteString("## Open tasks\n\n")
		for _, t := range board.Tasks {
			if !t.Completed && !strings.EqualFold(t.Status, "Done") {
				fmt.Fprintf(&s, "- %s [%s] %s (depends on: %s)\n", t.ID, t.Status, t.Title, strings.Join(t.DependsOn, ", "))
			}
		}
		underWay(&s, m)
		commits, err := project.Commits(r, 20)
		if err != nil {
			return "", err
		}
		s.WriteString("\n## Recent commits\n\n")
		for _, c := range commits {
			fmt.Fprintf(&s, "- %s %s\n", c.Short, c.Subject)
		}
		if m := project.Missing(r); len(m) > 0 {
			fmt.Fprintf(&s, "\nMissing standard files: %s\n", strings.Join(m, ", "))
		}
	}
	return s.String(), nil
}

func active(r agent.Run) bool {
	return r.Status == agent.Running || r.Status == agent.Review || r.Status == agent.Testing
}

// underWay lists the runs that are not merged yet, so that nobody plans the
// same work twice or sends two agents into the same file.
func underWay(s *strings.Builder, m *agent.Manager) {
	runs, redone := m.List(), map[string]bool{}
	for _, r := range runs {
		if active(r) {
			redone[r.Redoes] = true
		}
	}
	title := "\n## Work already under way\n\n"
	for _, r := range runs {
		k, _ := agent.KindByID(r.Kind)
		if !k.Edits || redone[r.ID] || !active(r) {
			continue
		}
		job, _, _ := strings.Cut(r.Prompt, "\n")
		state := "an agent is on it now"
		if files := m.Changed(r); len(files) > 0 {
			more := ""
			if len(files) > 30 {
				files, more = files[:30], fmt.Sprintf(" and %d more", len(files)-30)
			}
			state = "done, not merged yet, changes " + strings.Join(files, ", ") + more
		}
		fmt.Fprintf(s, "%s- %s (%s)\n", title, job, state)
		title = ""
	}
}
