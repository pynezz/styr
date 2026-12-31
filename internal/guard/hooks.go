package guard

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pynezz/styr/internal/gitx"
)

const marker = "# styr-guard"

var hookNames = []string{"pre-commit", "pre-merge-commit", "commit-msg", "pre-push"}

// HookStatus reports which guard hooks are active.
type HookStatus struct {
	Dir       string   `json:"dir"`
	Installed []string `json:"installed"`
	Missing   []string `json:"missing"`
}

func (s *Store) hooksDir() (string, error) {
	d, err := s.repo.Line("rev-parse", "--git-path", "hooks")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(s.repo.Dir, d)
	}
	return filepath.Clean(d), nil
}

// Hooks reports the state of the hooks.
func (s *Store) Hooks() (HookStatus, error) {
	dir, err := s.hooksDir()
	if err != nil {
		return HookStatus{}, err
	}
	st := HookStatus{Dir: dir, Installed: []string{}, Missing: []string{}}
	for _, n := range hookNames {
		b, err := os.ReadFile(filepath.Join(dir, n))
		fi, serr := os.Stat(filepath.Join(dir, n))
		if err == nil && serr == nil && fi.Mode()&0o111 != 0 && bytes.Contains(b, []byte(marker)) {
			st.Installed = append(st.Installed, n)
		} else {
			st.Missing = append(st.Missing, n)
		}
	}
	return st, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func hookScript(name, bin string) string {
	// The hook fails closed: if styr cannot be found, the commit is refused.
	return fmt.Sprintf(`#!/bin/sh
%s (installed by styr; remove with: styr guard uninstall)
STYR=%s
[ -x "$STYR" ] || STYR=$(command -v styr) || {
	echo "styr: not found, refusing so private terms cannot slip through." >&2
	echo "styr: reinstall it, or delete this hook: $0" >&2
	exit 1
}
chained="$0.local"
if [ %s = pre-push ]; then
	input=$(cat)
	printf '%%s\n' "$input" | "$STYR" hook %s "$@" || exit $?
	[ -x "$chained" ] && { printf '%%s\n' "$input" | "$chained" "$@"; exit $?; }
	exit 0
fi
if [ -x "$chained" ]; then "$chained" "$@" || exit $?; fi
exec "$STYR" hook %s "$@"
`, marker, shellQuote(bin), name, name, name)
}

// Install writes the hooks. An existing hook is kept as <name>.local and run
// first, so husky, pre-commit and hand written hooks keep working. The guard
// runs last so it sees whatever those hooks staged.
func (s *Store) Install(bin string) error {
	dir, err := s.hooksDir()
	if err != nil {
		return err
	}
	common, err := s.repo.CommonDir()
	if err != nil {
		return err
	}
	// A shared hooks directory would apply this repository's hook to others.
	if v, _ := s.repo.Line("config", "--get", "core.hooksPath"); v != "" {
		for _, root := range []string{s.repo.Dir, common} {
			if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
				goto ok
			}
		}
		return fmt.Errorf("core.hooksPath points outside this repository (%s); add `styr hook pre-commit` to that hook yourself", dir)
	}
ok:
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, n := range hookNames {
		p := filepath.Join(dir, n)
		old, err := os.ReadFile(p)
		if err == nil && !bytes.Contains(old, []byte(marker)) {
			if _, err := os.Lstat(p + ".local"); err == nil {
				return fmt.Errorf("both %s and %s.local exist; merge them first", p, p)
			}
			if err := os.Rename(p, p+".local"); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := gitx.WriteFile(p, []byte(hookScript(n, bin)), 0o755); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall removes the hooks and restores what was there before.
func (s *Store) Uninstall() error {
	dir, err := s.hooksDir()
	if err != nil {
		return err
	}
	for _, n := range hookNames {
		p := filepath.Join(dir, n)
		b, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(b, []byte(marker)) {
			continue
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		if _, err := os.Lstat(p + ".local"); err == nil {
			if err := os.Rename(p+".local", p); err != nil {
				return err
			}
		}
	}
	return nil
}
