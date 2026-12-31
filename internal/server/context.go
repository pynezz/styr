package server

import (
	"errors"
	"fmt"
	"strings"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/project"
)

// Context writes the project facts a run needs into its prompt.
func Context(r *gitx.Repo, o agent.Options) (string, error) {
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
		t, ok := board.Find(o.TaskID)
		if !ok {
			return "", errors.New("no such task")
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
