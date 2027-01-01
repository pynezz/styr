package agent

import (
	"encoding/json"
	"strings"
)

// Event is one line of a run's log, in a form every runner is mapped to.
type Event struct {
	Time int64  `json:"time"`
	Type string `json:"type"` // text, tool, status, error
	Text string `json:"text"`
}

// Plan is what the coordinator proposes.
type Plan struct {
	Summary string `json:"summary"`
	Jobs    []Job  `json:"jobs"`
}

// Job is one of the things it proposes.
type Job struct {
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Level  string `json:"level,omitempty"`
	Prompt string `json:"prompt"`
	Why    string `json:"why"`
	TaskID string `json:"task_id,omitempty"`
	// Where the job will probably change something.
	Files []string `json:"files,omitempty"`
}

type outcome struct {
	result string
	cost   float64
	failed bool
	plan   *Plan

	structured []byte // what came back in the form that was asked for
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// decode turns one line of runner output into events.
func decode(runner string, line []byte, o *outcome) []Event {
	var m map[string]any
	if (runner != "claude" && runner != "codex") || json.Unmarshal(line, &m) != nil {
		s := strings.TrimRight(string(line), "\r")
		if s == "" {
			return nil
		}
		if runner != "claude" && runner != "codex" {
			o.result = clip(o.result+s+"\n", 100_000)
		}
		return []Event{{Type: "text", Text: s}}
	}
	str := func(v any) string { s, _ := v.(string); return s }
	obj := func(v any) map[string]any { x, _ := v.(map[string]any); return x }
	var ev []Event
	switch str(m["type"]) {
	case "assistant":
		content, _ := obj(m["message"])["content"].([]any)
		for _, c := range content {
			b := obj(c)
			switch str(b["type"]) {
			case "text":
				ev = append(ev, Event{Type: "text", Text: str(b["text"])})
			case "tool_use":
				in := obj(b["input"])
				detail := ""
				for _, k := range []string{"file_path", "path", "pattern", "command", "query", "url"} {
					if detail = str(in[k]); detail != "" {
						break
					}
				}
				name := str(b["name"])
				if name == claudeRun {
					name = "Run"
				}
				ev = append(ev, Event{Type: "tool", Text: strings.TrimSpace(name + " " + clip(detail, 200))})
			}
		}
	case "result":
		o.result = str(m["result"])
		o.cost, _ = m["total_cost_usd"].(float64)
		o.failed, _ = m["is_error"].(bool)
		if so := m["structured_output"]; so != nil {
			o.structured, _ = json.Marshal(so)
			var p Plan
			if json.Unmarshal(o.structured, &p) == nil && p.Jobs != nil {
				o.plan = &p
				if o.result == "" {
					o.result = p.Summary
				}
			}
		}
		if o.failed && o.result == "" {
			o.result = str(m["subtype"])
		}
	case "item.completed":
		it := obj(m["item"])
		switch str(it["type"]) {
		case "agent_message":
			o.result = str(it["text"])
			ev = append(ev, Event{Type: "text", Text: o.result})
		case "command_execution":
			ev = append(ev, Event{Type: "tool", Text: "Run " + clip(str(it["command"]), 200)})
		case "mcp_tool_call":
			ev = append(ev, Event{Type: "tool", Text: strings.TrimSpace("Run " + clip(str(obj(it["arguments"])["command"]), 200))})
		case "file_change", "web_search":
			ev = append(ev, Event{Type: "tool", Text: str(it["type"])})
		}
	case "turn.failed", "error":
		o.failed = true
		msg := str(m["message"])
		if msg == "" {
			msg = str(obj(m["error"])["message"])
		}
		o.result = msg
		ev = append(ev, Event{Type: "error", Text: msg})
	}
	return ev
}
