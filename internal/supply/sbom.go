// Package supply reports what a project is made of: components, a CycloneDX
// SBOM, a technical fact sheet and local security checks.
package supply

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// Component is one third party dependency.
type Component struct {
	Ecosystem string `json:"ecosystem"` // golang, npm, pypi, cargo
	Name      string `json:"name"`
	Version   string `json:"version"`
	License   string `json:"license,omitempty"`
	Alg       string `json:"hash_alg,omitempty"`
	Hash      string `json:"hash,omitempty"` // hex
	Dev       bool   `json:"dev,omitempty"`
	Source    string `json:"source"` // manifest it came from
}

// PURL is the package URL.
func (c Component) PURL() string {
	name := c.Name
	if c.Ecosystem == "npm" {
		name = strings.Replace(name, "@", "%40", 1)
	}
	if c.Ecosystem == "pypi" {
		name = strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	}
	p := "pkg:" + c.Ecosystem + "/" + name
	if c.Version != "" {
		p += "@" + url.PathEscape(c.Version)
	}
	return p
}

// Inventory is what the manifests say.
type Inventory struct {
	Components []Component `json:"components"`
	Manifests  []string    `json:"manifests"`
	// Gaps are reasons the list may be incomplete.
	Gaps []string `json:"gaps"`
}

func read(r *gitx.Repo, rel string) ([]byte, error) {
	full, err := r.SafePath(rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 32<<20 {
		return nil, fmt.Errorf("%s is too large or not a file", rel)
	}
	return os.ReadFile(full)
}

// Collect reads every supported lock file and manifest.
func Collect(r *gitx.Repo, files []string) Inventory {
	inv := Inventory{Components: []Component{}, Manifests: []string{}, Gaps: []string{}}
	set := map[string]bool{}
	for _, f := range files {
		set[f] = true
	}
	hasSibling := func(f string, names ...string) bool {
		for _, n := range names {
			// A lock file may sit in this folder or, for workspaces, above it.
			for d := path.Dir(f); ; d = path.Dir(d) {
				if set[path.Join(d, n)] {
					return true
				}
				if d == "." {
					break
				}
			}
		}
		return false
	}
	for _, f := range files {
		if strings.Contains("/"+f, "/node_modules/") || strings.Contains("/"+f, "/vendor/") || strings.Contains("/"+f, "/testdata/") {
			continue
		}
		var parse func([]byte, string, *Inventory) error
		base := path.Base(f)
		switch {
		case base == "go.mod":
			parse = goMod
		case base == "package-lock.json":
			parse = npmLock
		case base == "uv.lock" || base == "poetry.lock":
			parse = func(b []byte, f string, i *Inventory) error { return tomlLock(b, f, "pypi", i) }
		case base == "Cargo.lock":
			parse = func(b []byte, f string, i *Inventory) error { return tomlLock(b, f, "cargo", i) }
		case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
			parse = requirements
		case base == "package.json" && !hasSibling(f, "package-lock.json"):
			inv.Gaps = append(inv.Gaps, f+": no package-lock.json (yarn, pnpm and bun lock files are not read yet)")
		case base == "pyproject.toml" && !hasSibling(f, "uv.lock", "poetry.lock"):
			inv.Gaps = append(inv.Gaps, f+": no uv.lock or poetry.lock, so its dependencies are not listed")
		case base == "Cargo.toml" && !hasSibling(f, "Cargo.lock"):
			inv.Gaps = append(inv.Gaps, f+": no Cargo.lock")
		case base == "pom.xml" || base == "build.gradle" || base == "Gemfile.lock" || base == "composer.lock":
			inv.Gaps = append(inv.Gaps, f+": this ecosystem is not supported yet")
		}
		if parse == nil {
			continue
		}
		b, err := read(r, f)
		if err == nil {
			err = parse(b, f, &inv)
		}
		if err != nil {
			inv.Gaps = append(inv.Gaps, f+": "+err.Error())
			continue
		}
		inv.Manifests = append(inv.Manifests, f)
	}
	seen := map[string]bool{}
	uniq := inv.Components[:0]
	for _, c := range inv.Components {
		if !seen[c.PURL()] {
			seen[c.PURL()] = true
			uniq = append(uniq, c)
		}
	}
	inv.Components = uniq
	sort.Slice(inv.Components, func(i, j int) bool { return inv.Components[i].PURL() < inv.Components[j].PURL() })
	return inv
}

func goMod(b []byte, f string, inv *Inventory) error {
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if i := strings.Index(l, "//"); i >= 0 {
			l = strings.TrimSpace(l[:i])
		}
		switch {
		case l == "require (":
			in = true
			continue
		case in && l == ")":
			in = false
			continue
		case strings.HasPrefix(l, "require "):
			l = strings.TrimPrefix(l, "require ")
		case strings.HasPrefix(l, "replace"):
			inv.Gaps = append(inv.Gaps, f+": replace directives are not applied")
			continue
		case !in:
			continue
		}
		if w := strings.Fields(l); len(w) == 2 {
			inv.Components = append(inv.Components, Component{Ecosystem: "golang", Name: w[0], Version: w[1], Source: f})
		}
	}
	return nil
}

func npmLock(b []byte, f string, inv *Inventory) error {
	var lock struct {
		Version  int `json:"lockfileVersion"`
		Packages map[string]struct {
			Name      string `json:"name"`
			Version   string `json:"version"`
			License   any    `json:"license"`
			Integrity string `json:"integrity"`
			Dev       bool   `json:"dev"`
			Link      bool   `json:"link"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		return err
	}
	if lock.Packages == nil {
		return fmt.Errorf("lockfileVersion %d is too old, run npm install with npm 7 or newer", lock.Version)
	}
	for key, p := range lock.Packages {
		i := strings.LastIndex(key, "node_modules/")
		if i < 0 || p.Link || p.Version == "" {
			continue
		}
		c := Component{Ecosystem: "npm", Name: key[i+len("node_modules/"):], Version: p.Version, Dev: p.Dev, Source: f}
		if p.Name != "" {
			c.Name = p.Name
		}
		if s, ok := p.License.(string); ok {
			c.License = s
		}
		if alg, data, ok := strings.Cut(strings.SplitN(p.Integrity, " ", 2)[0], "-"); ok {
			if raw, err := base64.StdEncoding.DecodeString(data); err == nil {
				name := map[string]string{"sha512": "SHA-512", "sha256": "SHA-256", "sha1": "SHA-1", "sha384": "SHA-384"}[alg]
				if name != "" {
					c.Alg, c.Hash = name, hex.EncodeToString(raw)
				}
			}
		}
		inv.Components = append(inv.Components, c)
	}
	return nil
}

func tomlLock(b []byte, f, eco string, inv *Inventory) error {
	var cur *Component
	local := false
	flush := func() {
		if cur != nil && cur.Name != "" && !local {
			inv.Components = append(inv.Components, *cur)
		}
		cur, local = nil, false
	}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "[[package]]" {
			flush()
			cur = &Component{Ecosystem: eco, Source: f}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(l, "[") { // sub table of this package
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		s := strings.Trim(v, `"`)
		switch k {
		case "name":
			if cur.Name == "" {
				cur.Name = s
			}
		case "version":
			if cur.Version == "" {
				cur.Version = s
			}
		case "checksum":
			if eco == "cargo" && len(s) == 64 {
				cur.Alg, cur.Hash = "SHA-256", s
			}
		case "source":
			// uv marks the project itself as editable or virtual.
			local = strings.Contains(v, "editable") || strings.Contains(v, "virtual")
		}
	}
	flush()
	return sc.Err()
}

var reqRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(?:\[[^\]]*\])?\s*==\s*([A-Za-z0-9.+!_-]+)`)

func requirements(b []byte, f string, inv *Inventory) error {
	unpinned := 0
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "-") {
			continue
		}
		if m := reqRe.FindStringSubmatch(l); m != nil {
			inv.Components = append(inv.Components, Component{Ecosystem: "pypi", Name: m[1], Version: m[2], Source: f})
		} else {
			unpinned++
		}
	}
	if unpinned > 0 {
		inv.Gaps = append(inv.Gaps, fmt.Sprintf("%s: %d requirements are not pinned with ==", f, unpinned))
	}
	return nil
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

var spdxRe = regexp.MustCompile(`^[A-Za-z0-9.+-]+$`)

// CycloneDX renders the inventory as a CycloneDX 1.7 JSON document.
func CycloneDX(r *gitx.Repo, inv Inventory, version string) ([]byte, error) {
	name := path.Base(strings.ReplaceAll(r.Dir, `\`, "/"))
	rootVersion, _ := r.Line("describe", "--tags", "--always", "--dirty")
	comps := []map[string]any{}
	refs := []string{}
	for _, c := range inv.Components {
		m := map[string]any{"type": "library", "bom-ref": c.PURL(), "name": c.Name, "purl": c.PURL()}
		if c.Version != "" {
			m["version"] = c.Version
		}
		if c.Dev {
			m["scope"] = "excluded"
		}
		if c.Hash != "" {
			m["hashes"] = []any{map[string]any{"alg": c.Alg, "content": c.Hash}}
		}
		switch {
		case c.License == "":
		case strings.ContainsAny(c.License, " ()"):
			m["licenses"] = []any{map[string]any{"expression": c.License}}
		case spdxRe.MatchString(c.License):
			// name rather than id: the value is not validated against the SPDX list.
			m["licenses"] = []any{map[string]any{"license": map[string]any{"name": c.License}}}
		}
		comps = append(comps, m)
		refs = append(refs, c.PURL())
	}
	rootRef := "project:" + name
	aggregate := "unknown" // lock files do not prove completeness
	if len(inv.Gaps) > 0 {
		aggregate = "incomplete"
	}
	doc := map[string]any{
		"$schema": "http://cyclonedx.org/schema/bom-1.7.schema.json", "bomFormat": "CycloneDX", "specVersion": "1.7",
		"serialNumber": uuid(), "version": 1,
		"metadata": map[string]any{
			"timestamp":  time.Now().UTC().Format(time.RFC3339),
			"lifecycles": []any{map[string]any{"phase": "pre-build"}},
			"tools":      map[string]any{"components": []any{map[string]any{"type": "application", "name": "styr", "version": version}}},
			"component":  map[string]any{"type": "application", "bom-ref": rootRef, "name": name, "version": rootVersion},
		},
		"components":   comps,
		"dependencies": []any{map[string]any{"ref": rootRef, "dependsOn": refs}},
		"compositions": []any{map[string]any{"aggregate": aggregate, "assemblies": []string{rootRef}}},
	}
	return json.MarshalIndent(doc, "", "  ")
}
