package project

import (
	"bytes"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/pynezz/styr/internal/gitx"
)

// undecided stands in for a purpose nobody has written down yet.
const undecided = "Still being figured out. That is fine."

// Name is what the project calls itself, or else its folder.
func Name(r *gitx.Repo) string {
	if n := readConfig(r).name; n != "" {
		return n
	}
	return filepath.Base(r.Dir)
}

// CleanName turns what someone typed into a one line project name.
func CleanName(s string) (string, error) {
	s = oneLine(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if s == "" {
		return "", errors.New("give the project a name")
	}
	if len([]rune(s)) > 80 {
		return "", errors.New("that name is a bit long, keep it under 80 characters")
	}
	return s, nil
}

// FolderName is the folder a project with this name goes in.
func FolderName(name string) string { return strings.ToLower(slug(name)) }

func untouched(r *gitx.Repo, file string) bool {
	b, ok := readSmall(r, file, 1<<20)
	if !ok {
		return false
	}
	s, err := render(file, filepath.Base(r.Dir), "")
	return err == nil && s == string(b)
}

// Fresh reports whether nobody has said yet what this project is.
func Fresh(r *gitx.Repo) bool {
	return untouched(r, "README.md") || (!exists(r, "README.md") && !r.HasHead())
}

// HasCode reports whether there is more here than notes and settings.
func HasCode(files []string) bool {
	for _, f := range files {
		base := path.Base(f)
		switch strings.ToLower(path.Ext(f)) {
		case ".md", ".yml", ".yaml", ".txt", ".png", ".jpg", ".jpeg", ".webp", ".svg", ".gif", ".pdf":
			continue
		}
		if strings.HasPrefix(base, ".") || strings.HasPrefix(strings.ToUpper(base), "LICEN") {
			continue
		}
		return true
	}
	return false
}

func changes(r *gitx.Repo, paths []string) (map[string]string, error) {
	out := map[string]string{}
	z, err := r.Z(append([]string{"status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--"}, paths...)...)
	for _, e := range z {
		if len(e) > 3 {
			out[e[3:]] = e[:2]
		}
	}
	return out, err
}

// Start writes the project's name and purpose into its standard files. Files
// someone has already edited are left alone. It returns the files that belong
// in a commit: the ones written here, and standard files git has never seen.
func Start(r *gitx.Repo, name, purpose string) ([]string, error) {
	if purpose = strings.TrimSpace(purpose); purpose == "" {
		purpose = undecided
	}
	cfg := BacklogDir(r) + "/config.yml"
	standard := append(append([]string{}, scaffold...), "CLAUDE.md", ".gitignore", cfg)
	before, err := changes(r, standard)
	if err != nil {
		return nil, err
	}
	wrote := map[string]bool{}
	write := func(rel, body string) error {
		full, err := r.SafePath(rel)
		if err != nil {
			return err
		}
		wrote[rel] = true
		return gitx.WriteFile(full, []byte(body), 0o644)
	}
	for _, f := range scaffold {
		if !untouched(r, f) {
			continue
		}
		s, err := render(f, name, purpose)
		if err == nil {
			err = write(f, s)
		}
		if err != nil {
			return nil, err
		}
	}
	if b, ok := readSmall(r, cfg, 1<<20); ok && string(b) == boardConfig(filepath.Base(r.Dir)) {
		if err := write(cfg, boardConfig(name)); err != nil {
			return nil, err
		}
	}
	made, err := initAs(r, name, purpose)
	for _, m := range made {
		wrote[m] = true
	}
	if err != nil {
		return nil, err
	}
	after, err := changes(r, standard)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, f := range standard {
		code, changed := after[f]
		_, dirty := before[f]
		isNew := code == "??" || strings.HasPrefix(code, "A")
		if changed && (isNew || (wrote[f] && !dirty)) {
			if st, err := os.Lstat(filepath.Join(r.Dir, f)); err == nil && !st.IsDir() {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// Differs reports whether a file in tree is not the same as in r.
func Differs(tree, r *gitx.Repo, file string) bool {
	a, ok := readSmall(tree, file, 1<<20)
	if !ok {
		return false
	}
	b, _ := readSmall(r, file, 1<<20)
	return !bytes.Equal(a, b)
}
