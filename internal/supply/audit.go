package supply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
)

// Issue is one audit result.
type Issue struct {
	Severity string `json:"severity"` // critical, serious, warning
	Title    string `json:"title"`
	Where    string `json:"where,omitempty"`
	Fix      string `json:"fix"`
}

var (
	fromRe   = regexp.MustCompile(`(?im)^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)(?:\s+AS\s+(\S+))?`)
	userRe   = regexp.MustCompile(`(?im)^\s*USER\s+(\S+)`)
	usesRe   = regexp.MustCompile(`(?m)^\s*-?\s*uses:\s*([^\s#]+)`)
	pipeShRe = regexp.MustCompile(`(?m)(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(ba|z)?sh\b`)
	shaRe    = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Audit runs checks that need no network and no AI.
func Audit(r *gitx.Repo, files []string, inv Inventory) []Issue {
	out := []Issue{}
	add := func(sev, title, where, fix string) { out = append(out, Issue{sev, title, where, fix}) }

	tracked, _ := r.Z("ls-files", "-z")
	for _, f := range tracked {
		base := path.Base(f)
		example := strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".template")
		switch {
		case (base == ".env" || strings.HasPrefix(base, ".env.")) && !example:
			add("critical", "Env file is tracked by git", f, "git rm --cached it, ignore it, and rotate every value in it")
		case base == "id_rsa" || base == "id_ed25519" || strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".p12"):
			add("critical", "Key material is tracked by git", f, "Remove it from the repository and rotate the key")
		}
	}
	for _, f := range files {
		base := path.Base(f)
		isDocker := base == "Dockerfile" || base == "Containerfile" || strings.HasSuffix(base, ".Dockerfile") || strings.HasPrefix(base, "Dockerfile.")
		isCI := strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml"))
		isSh := strings.HasSuffix(f, ".sh") || isDocker || isCI
		if !isDocker && !isCI && !isSh {
			continue
		}
		b, err := read(r, f)
		if err != nil {
			continue
		}
		s := string(b)
		if isDocker {
			stages := map[string]bool{"scratch": true}
			for _, m := range fromRe.FindAllStringSubmatch(s, -1) {
				if img := m[1]; !stages[strings.ToLower(img)] && !strings.Contains(img, "@sha256:") && !strings.Contains(img, "$") {
					add("warning", "Base image is not pinned by digest: "+img, f, "Use image@sha256:… so rebuilds cannot change underneath you")
				}
				if m[2] != "" {
					stages[strings.ToLower(m[2])] = true
				}
			}
			users := userRe.FindAllStringSubmatch(s, -1)
			if len(users) == 0 || users[len(users)-1][1] == "root" || users[len(users)-1][1] == "0" {
				add("serious", "Container runs as root", f, "Add a USER instruction with a non-root account")
			}
		}
		if isCI {
			for _, m := range usesRe.FindAllStringSubmatch(s, -1) {
				ref := strings.Trim(m[1], `"'`)
				if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "docker://") {
					continue
				}
				if _, v, ok := strings.Cut(ref, "@"); ok && !shaRe.MatchString(v) {
					add("warning", "Action is pinned to a movable tag: "+ref, f, "Pin to the full commit SHA")
				}
			}
			if strings.Contains(s, "pull_request_target") {
				add("serious", "Workflow uses pull_request_target", f, "Never check out or run code from the pull request in this workflow")
			}
			if !strings.Contains(s, "permissions:") {
				add("warning", "Workflow does not limit token permissions", f, "Add a top level permissions: block")
			}
		}
		if pipeShRe.MatchString(s) {
			add("warning", "Script pipes a download straight into a shell", f, "Download, verify a checksum or signature, then run")
		}
	}
	for _, g := range inv.Gaps {
		add("warning", "Dependency list is incomplete", g, "Commit a lock file with pinned versions")
	}
	if st, err := guard.Open(r); err == nil {
		if h, err := st.Hooks(); err == nil && len(h.Missing) > 0 {
			add("serious", "Private terms guard is not installed", h.Dir, "Run styr guard install")
		}
		if found, err := st.All(); err != nil {
			add("serious", "Private terms scan failed", "", err.Error())
		} else {
			for i, f := range found {
				if i == 50 {
					add("critical", fmt.Sprintf("%d more private terms found", len(found)-50), "", "Run styr guard check --all")
					break
				}
				add("critical", "Private term in the working tree: "+f.Label, fmt.Sprintf("%s:%d", f.Path, f.Line), "Allow, mask or remove it on the Guard page")
			}
		}
	}
	if _, err := os.Stat(path.Join(r.Dir, "SECURITY.md")); err != nil {
		add("warning", "No SECURITY.md", "", "Say how to report a vulnerability")
	}
	rank := map[string]int{"critical": 0, "serious": 1, "warning": 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Severity] < rank[out[j].Severity] })
	return out
}

// Vuln is an advisory that affects a component.
type Vuln struct {
	ID      string `json:"id"`
	Package string `json:"package"`
}

// OSVURL is the OSV batch endpoint.
var OSVURL = "https://api.osv.dev/v1/querybatch"

// Vulns asks OSV about every component. It sends package names and versions to
// a third party, so it only runs when the user asks for it.
func Vulns(ctx context.Context, comps []Component) ([]Vuln, error) {
	out := []Vuln{}
	eco := map[string]string{"golang": "Go", "npm": "npm", "pypi": "PyPI", "cargo": "crates.io"}
	type query struct {
		Package map[string]string `json:"package"`
		Version string            `json:"version"`
	}
	client := &http.Client{Timeout: 30 * time.Second}
	for start := 0; start < len(comps); start += 500 {
		batch := comps[start:min(start+500, len(comps))]
		qs := []query{}
		for _, c := range batch {
			qs = append(qs, query{map[string]string{"name": c.Name, "ecosystem": eco[c.Ecosystem]}, strings.TrimPrefix(c.Version, "v")})
		}
		body, err := json.Marshal(map[string]any{"queries": qs})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, OSVURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("could not reach OSV: %w", err)
		}
		var reply struct {
			Results []struct {
				Vulns []struct {
					ID string `json:"id"`
				} `json:"vulns"`
			} `json:"results"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&reply)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("OSV answered %s", res.Status)
		}
		if err != nil {
			return nil, err
		}
		for i, r := range reply.Results {
			if i >= len(batch) {
				break
			}
			for _, v := range r.Vulns {
				out = append(out, Vuln{ID: v.ID, Package: batch[i].PURL()})
			}
		}
	}
	return out, nil
}
