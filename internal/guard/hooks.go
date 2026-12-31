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

// hookScript is one guard hook. chained is the shell expression for the hook
// that was there before.
func hookScript(name, bin, chained string) string {
	// The hook fails closed: if styr cannot be found, the commit is refused.
	return fmt.Sprintf(`#!/bin/sh
%s (installed by styr; remove with: styr guard uninstall)
STYR=%s
[ -x "$STYR" ] || STYR=$(command -v styr) || {
	echo "styr: not found, refusing so private terms cannot slip through." >&2
	echo "styr: reinstall it, or delete this hook: $0" >&2
	exit 1
}
chained=%s
if [ %s = pre-push ]; then
	input=$(cat)
	printf '%%s\n' "$input" | "$STYR" hook %s "$@" || exit $?
	[ -x "$chained" ] && { printf '%%s\n' "$input" | "$chained" "$@"; exit $?; }
	exit 0
fi
if [ -x "$chained" ]; then "$chained" "$@" || exit $?; fi
exec "$STYR" hook %s "$@"
`, marker, shellQuote(bin), chained, name, name, name)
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
	if v, _ := s.repo.Line("config", "--get", "core.hooksPath"); v != "" {
		_, inGit := within(common, dir)
		rel, inTree := within(s.repo.Dir, dir)
		switch {
		case inGit && dir == s.ownHooks(common):
			// Installed before next to the project's own hooks: refresh.
			if was, _ := s.repo.Line("config", "--local", "--type=path", "--get", "styr.hooksPath"); was != "" {
				if !filepath.IsAbs(was) {
					was = filepath.Join(s.repo.Dir, was)
				}
				if rel, ok := within(s.repo.Dir, was); ok {
					return s.installBeside(common, rel, bin)
				}
			}
		case inGit:
		case !inTree:
			// A shared hooks directory would apply this repository's hook to others.
			return fmt.Errorf("core.hooksPath points outside this repository (%s); add `styr hook pre-commit` to that hook yourself", dir)
		case !s.ignored(rel):
			// The project keeps its hooks in git. Ours name a path on this
			// machine, so they must not end up in there.
			if err := s.installBeside(common, rel, bin); err != nil {
				return err
			}
			if _, err := s.repo.Line("config", "--local", "styr.hooksPath", v); err != nil {
				return err
			}
			if _, err := s.repo.Line("config", "--local", "core.hooksPath", s.ownHooks(common)); err != nil {
				return err
			}
			return removeFrom(dir) // styr 0.2.0 and earlier did write there
		}
	}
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
		if err := gitx.WriteFile(p, []byte(hookScript(n, bin, `"$0.local"`)), 0o755); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func within(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

func (s *Store) ignored(dir string) bool {
	_, err := s.repo.Line("check-ignore", "-q", "--", filepath.ToSlash(filepath.Join(dir, hookNames[0])))
	return err == nil
}

func (s *Store) ownHooks(common string) string { return filepath.Join(common, "styr", "hooks") }

// Hooks git may run that the guard has no interest in. Hooks whose mere
// presence changes what git does are left out.
var otherHooks = []string{"applypatch-msg", "pre-applypatch", "post-applypatch", "prepare-commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "post-rewrite", "pre-auto-gc", "sendemail-validate"}

// installBeside writes the hooks inside .git and has them call the project's
// own, which stay where they are. rel is that folder in the working tree. Git
// runs hooks from the top of the tree, so it works in every worktree.
func (s *Store) installBeside(common, rel, bin string) error {
	own := s.ownHooks(common)
	write := func(name, script string) error {
		p := filepath.Join(own, name)
		if err := gitx.WriteFile(p, []byte(script), 0o755); err != nil {
			return err
		}
		return os.Chmod(p, 0o755)
	}
	for _, n := range hookNames {
		if err := write(n, hookScript(n, bin, shellQuote(filepath.Join(rel, n)))); err != nil {
			return err
		}
	}
	for _, n := range otherHooks {
		script := fmt.Sprintf("#!/bin/sh\n%s (runs the project's own hook)\nhook=%s\n[ -x \"$hook\" ] || exit 0\nexec \"$hook\" \"$@\"\n", marker, shellQuote(filepath.Join(rel, n)))
		if err := write(n, script); err != nil {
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
	common, err := s.repo.CommonDir()
	if err != nil {
		return err
	}
	if was, _ := s.repo.Line("config", "--local", "--get", "styr.hooksPath"); was != "" && dir == s.ownHooks(common) {
		if _, err := s.repo.Line("config", "--local", "--unset-all", "core.hooksPath"); err != nil {
			return err
		}
		// It may have come from the user's global settings all along.
		if now, _ := s.repo.Line("config", "--get", "core.hooksPath"); now != was {
			if _, err := s.repo.Line("config", "--local", "core.hooksPath", was); err != nil {
				return err
			}
		}
		if _, err := s.repo.Line("config", "--local", "--unset-all", "styr.hooksPath"); err != nil {
			return err
		}
		return os.RemoveAll(dir)
	}
	return removeFrom(dir)
}

// removeFrom takes the guard's hooks out of a folder.
func removeFrom(dir string) error {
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
