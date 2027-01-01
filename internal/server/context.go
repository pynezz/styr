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
	if o.Kind == agent.Setup || o.Kind == agent.Answers {
		guide, err := project.TaskGuide(r)
		return "## Task files\n\n" + guide, err
	}
	overview := o.Kind == "coordinator" || o.Kind == agent.CheckIdea || o.Kind == agent.SuggestOne
	if o.TaskID == "" && !overview {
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
	if overview {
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
	if overview {
		if r, err := m.Recipe(); err == nil && r != nil {
			s.WriteString("\n## Levels\n\nEvery job is tested before it goes in, and done again one level up if that fails. So when in doubt between two levels, take the lower one.\n")
		} else {
			s.WriteString("\n## Levels\n\nNothing tests the jobs here, a person has to notice what is wrong. So when in doubt between two levels, take the higher one.\n")
		}
	}
	if o.Kind == agent.SuggestOne {
		suggested(&s, m.Ideas())
	}
	return s.String(), nil
}

func active(r agent.Run) bool {
	return r.Status == agent.Running || r.Status == agent.Review || r.Status == agent.Testing
}

// suggested lists what came up before, so that nobody has to refuse it twice.
func suggested(s *strings.Builder, ideas []agent.Idea) {
	title := "\n## Suggested before\n\n"
	for n, i := range ideas {
		if i.Title == "" || n >= 100 {
			continue
		}
		state := map[string]string{agent.Refused: "refused", agent.Awaiting: "not now", agent.Doing: "said yes", agent.Noted: "said yes"}[i.Status]
		if state == "" {
			state = "no answer yet"
		}
		fmt.Fprintf(s, "%s- %s (%s)\n", title, i.Title, state)
		title = ""
	}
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
