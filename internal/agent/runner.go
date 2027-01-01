package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"

	"github.com/pynezz/styr/internal/box"
)

// Kind is a type of job with its own instructions and permissions.
type Kind struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	Edits bool   `json:"edits"` // may change files
	Web   bool   `json:"web"`
	brief string
	apply bool // merge by itself when only project paperwork changed
}

// Kinds are the built in jobs.
var Kinds = []Kind{
	{ID: "task", Name: "Task", About: "Carry out one well defined piece of work.", Edits: true,
		brief: "Carry out the job below. Keep the change focused, follow AGENTS.md, and add a line under [Unreleased] in CHANGELOG.md if users would notice the change. Leave the lines that are already there as they are."},
	{ID: "research", Name: "Research", About: "Investigate a question and report with sources. Changes nothing.", Web: true,
		brief: "Research the question below. Answer first, then the evidence with links or file:line references. Say what you could not verify."},
	{ID: "verify-docs", Name: "Verify docs", About: "Check that the docs still match the code. Changes nothing.",
		brief: "Check the documentation against the code. List each claim that is wrong or stale with its file:line, what the code does, and the fix."},
	{ID: "write-docs", Name: "Write docs", About: "Write or update project documentation.", Edits: true,
		brief: "Write or update documentation for the request below. Only state what you confirmed in the code."},
	{ID: "security-audit", Name: "Security audit", About: "Review the code for vulnerabilities. Changes nothing.",
		brief: "Audit this repository for security problems: injection, authentication and authorisation, secrets handling, cryptography, path handling, unsafe deserialisation, dependencies and CI. For each finding give severity, file:line, how it could be exploited and the fix. Report only what you can trace in the code, and say what you did not cover."},
	{ID: "coordinator", Name: "Coordinator", About: "Read the project state and propose the next jobs.",
		brief: "You are the project coordinator. Study the plans, tasks and recent history, then propose at most 6 next jobs that can each be done independently. Do not do them yourself.\n\nThe jobs run at the same time, each on its own copy of the project, and are merged one by one. Two jobs that change the same file will clash. So look up which files each job will probably change and list them, leaving out CHANGELOG.md. Do not propose two jobs that need the same file, or one that needs a file from the work already under way: make them one job, or leave the later one out and mention it in the summary."},
	{ID: Setup, Name: "Set up", About: "Turn a name and a purpose into a plan, docs and first tasks.", Edits: true, apply: true,
		brief: `You are setting up a project so that people and coding agents can start working on it right away. The person gave you its name and purpose below. Everything else is up to you. If there is code here already, look through it first and describe what is really there.

Do this, in this order. The person is watching the files appear, so write each one as soon as it is ready:

1. PLAN.md: the goal in a sentence or two, then 2 to 4 milestones as "## " headings, each with a short "- [ ] " checklist.
2. The first 4 to 8 tasks, one file each, most important first. Make them small enough for one sitting. The first one must be possible to start right now. Where a task installs, builds or tests something, say that it happens in Podman.
3. AGENTS.md: replace the placeholder text with what you know. Leave a build command out rather than guess it. The rule that nothing gets installed on the host and that everything runs in Podman always stays, also when there is no code yet. Swap the example under it for one that fits the project: the container image, and the folder its dependencies go in, once for each part if there are several.
4. README.md: short and plain, what it is and who it is for.

Where the purpose leaves something open, make a sensible choice and list it under "## Open questions" in PLAN.md. Do not ask and do not wait. Do not write code yet, and do not create other files. Files someone has already written stay as they are, except where they still hold placeholder text.

Write in the language the person used, in a relaxed and direct tone. Finish with two or three sentences to the person: what you set up and what to start with.`},
}

// Setup is the kind that fills in a new project.
const Setup = "setup"

// KindByID finds a kind.
func KindByID(id string) (Kind, bool) {
	for _, k := range Kinds {
		if k.ID == id {
			return k, true
		}
	}
	return Kind{}, false
}

const planSchema = `{"type":"object","required":["summary","jobs"],"properties":{"summary":{"type":"string"},"jobs":{"type":"array","maxItems":6,"items":{"type":"object","required":["title","kind","prompt","why","files"],"properties":{"title":{"type":"string"},"kind":{"enum":["task","research","verify-docs","write-docs","security-audit"]},"prompt":{"type":"string"},"why":{"type":"string"},"task_id":{"type":"string"},"files":{"type":"array","items":{"type":"string"}}}}}}}`

// claudeRun is what Claude Code calls the tool that runs commands.
const claudeRun = "mcp__" + box.Server + "__" + box.Tool

// Runner is an agent command line tool.
type Runner struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Available bool     `json:"available"`
	Command   []string `json:"-"` // custom runners
}

// Runners lists the tools found on this machine, plus custom ones from
// <config>/runners.json. Custom runners come only from the user's own config:
// a repository must not be able to choose what gets executed.
func Runners(configDir string) []Runner {
	out := []Runner{{ID: "claude", Name: "Claude Code"}, {ID: "codex", Name: "Codex"}}
	for i := range out {
		_, err := exec.LookPath(out[i].ID)
		out[i].Available = err == nil
	}
	var custom map[string]struct {
		Name    string   `json:"name"`
		Command []string `json:"command"`
	}
	if b, err := os.ReadFile(configDir + "/runners.json"); err == nil && json.Unmarshal(b, &custom) == nil {
		ids := []string{}
		for id := range custom {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			c := custom[id]
			if len(c.Command) == 0 || id == "claude" || id == "codex" {
				continue
			}
			_, err := exec.LookPath(c.Command[0])
			out = append(out, Runner{ID: id, Name: c.Name, Command: c.Command, Available: err == nil})
		}
	}
	return out
}

// command builds the process for a run. The prompt is always sent on stdin so
// it never shows up in the process list. boxed starts the server that runs
// shell commands in containers, for jobs that may use them. trees are the
// folders Codex could know the project by.
func command(rn Runner, k Kind, o Options, boxed, trees []string) (*exec.Cmd, error) {
	switch rn.ID {
	case "claude":
		tools := []string{"Read", "Glob", "Grep"}
		if k.Edits {
			tools = append(tools, "Edit", "Write")
		}
		if k.Web {
			tools = append(tools, "WebSearch", "WebFetch")
		}
		args := []string{"-p", "--output-format", "stream-json", "--verbose",
			// Settings and hooks committed to the repository are not loaded.
			"--setting-sources", "user", "--strict-mcp-config",
			"--permission-mode", "dontAsk", "--tools", strings.Join(tools, ",")}
		allow := []string{}
		for _, t := range tools {
			switch t {
			case "Edit":
				allow = append(allow, "Edit(./**)") // covers Write too
			case "Write":
			case "Read", "Glob", "Grep":
				// No rule on purpose. Reads are then limited to the worktree.
			default:
				allow = append(allow, t)
			}
		}
		if o.Commands {
			// Bash stays off: it would run on this machine.
			b, err := json.Marshal(map[string]any{"mcpServers": map[string]any{box.Server: map[string]any{"command": boxed[0], "args": boxed[1:]}}})
			if err != nil {
				return nil, err
			}
			args = append(args, "--mcp-config", string(b))
			allow = append(allow, claudeRun)
		}
		if len(allow) > 0 {
			args = append(args, "--allowedTools", strings.Join(allow, ","))
		}
		if o.Model != "" {
			args = append(args, "--model", o.Model)
		}
		if o.BudgetUSD > 0 {
			args = append(args, "--max-budget-usd", fmt.Sprintf("%.2f", o.BudgetUSD))
		}
		if k.ID == "coordinator" {
			args = append(args, "--json-schema", planSchema)
		}
		return exec.Command("claude", args...), nil
	case "codex":
		sandbox := "read-only"
		if k.Edits || o.Commands {
			sandbox = "workspace-write"
		}
		// Codex reads files with its own shell, so that one stays. Without a
		// network it cannot install anything here.
		args := []string{"exec", "--json", "--sandbox", sandbox, "-c", "sandbox_workspace_write.network_access=false",
			// The person's own servers, apps and plugins would run on this
			// machine, with the person's accounts. Their login still counts.
			"--ignore-user-config", "-c", "features.apps=false", "-c", "features.plugins=false"}
		// Codex loads settings from a repository it trusts, which can start
		// programs, and it trusts and remembers any it may write to.
		trust := []string{}
		for _, t := range trees {
			b, err := json.Marshal(t)
			if err != nil {
				return nil, err
			}
			if e := string(b) + `={trust_level="untrusted"}`; !slices.Contains(trust, e) {
				trust = append(trust, e)
			}
		}
		args = append(args, "-c", "projects={"+strings.Join(trust, ",")+"}")
		if o.Commands {
			bin, err := json.Marshal(boxed[0]) // also a valid TOML string
			if err != nil {
				return nil, err
			}
			rest, err := json.Marshal(boxed[1:])
			if err != nil {
				return nil, err
			}
			server := "mcp_servers." + box.Server + "."
			args = append(args, "-c", server+"command="+string(bin), "-c", server+"args="+string(rest), "-c", server+"required=true",
				"-c", server+"tool_timeout_sec=900", "-c", server+"tools."+box.Tool+`.approval_mode="approve"`)
		}
		if o.Model != "" {
			args = append(args, "--model", o.Model)
		}
		return exec.Command("codex", append(args, "-")...), nil
	}
	if len(rn.Command) > 0 {
		c := exec.Command(rn.Command[0], rn.Command[1:]...)
		c.Env = append(os.Environ(), "STYR_KIND="+k.ID, fmt.Sprintf("STYR_EDITS=%t", k.Edits))
		return c, nil
	}
	return nil, fmt.Errorf("unknown runner %q", rn.ID)
}
