package project

import "strings"

// A deliberately small YAML subset: top level scalars, inline lists and block
// lists, which is all task frontmatter and the Backlog.md config use.

type yamlMap map[string][]string

func (m yamlMap) str(k string) string {
	if v := m[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (m yamlMap) list(k string) []string {
	out := []string{}
	for _, v := range m[k] {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s[1 : len(s)-1])
	}
	return s
}

func splitInline(s string) []string {
	var out []string
	var cur strings.Builder
	var q rune
	for _, r := range s {
		switch {
		case q != 0:
			if r == q {
				q = 0
			}
		case r == '\'' || r == '"':
			q = r
		case r == ',':
			out = append(out, unquote(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if strings.TrimSpace(cur.String()) != "" {
		out = append(out, unquote(cur.String()))
	}
	return out
}

func parseYAML(src string) yamlMap {
	m := yamlMap{}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	key := ""
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "- ") && key != "" {
			m[key] = append(m[key], unquote(t[2:]))
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok || strings.HasPrefix(l, " ") {
			continue
		}
		key = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch {
		case v == "":
			m[key] = nil
		case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]"):
			m[key] = splitInline(v[1 : len(v)-1])
		case v == "|" || v == ">" || v == "|-" || v == ">-":
			var block []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || lines[i+1] == "") {
				i++
				block = append(block, strings.TrimSpace(lines[i]))
			}
			sep := " "
			if v[0] == '|' {
				sep = "\n"
			}
			m[key] = []string{strings.TrimSpace(strings.Join(block, sep))}
		default:
			m[key] = []string{unquote(v)}
		}
	}
	return m
}

func quoteYAML(s string) string { return "'" + strings.ReplaceAll(oneLine(s), "'", "''") + "'" }

func yamlList(v []string) string {
	q := []string{}
	for _, s := range v {
		if oneLine(s) != "" {
			q = append(q, quoteYAML(s))
		}
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func splitFrontmatter(src string) (front, body string) {
	s := strings.TrimPrefix(src, "\ufeff")
	lines := strings.Split(s, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return "", s
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return strings.Join(lines[1:i], "\n"), strings.Join(lines[i+1:], "\n")
		}
	}
	return "", s
}

// setField replaces or appends one top level frontmatter field.
func setField(src, key, value string) string {
	lines := strings.Split(src, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return "---\n" + key + ": " + value + "\n---\n" + src
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			lines = append(lines[:i], append([]string{key + ": " + value}, lines[i:]...)...)
			break
		}
		if strings.HasPrefix(lines[i], key+":") {
			lines[i] = key + ": " + value
			break
		}
	}
	return strings.Join(lines, "\n")
}
