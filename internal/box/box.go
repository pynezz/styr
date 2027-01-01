// Package box runs an agent's commands in Podman containers, so that nothing
// a project depends on is installed on the person's machine.
package box

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	work    = "/work"     // the project, inside the container
	home    = "/home/box" // survives from one command to the next
	limit   = 10 * time.Minute
	maxDeps = 64
)

// Box is where the commands of one run are executed.
type Box struct {
	id      string
	dir     string
	network bool
	kept    map[string]bool

	mu sync.Mutex // one command at a time
}

var idRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// New prepares a box for a run and its worktree. Call it before the agent has
// changed anything, because dependencies found now are taken to be committed.
func New(id, dir string, network bool) (*Box, error) {
	if !idRe.MatchString(id) {
		return nil, errors.New("not a run id")
	}
	if !filepath.IsAbs(dir) {
		return nil, errors.New("the worktree must be an absolute path")
	}
	return &Box{id: id, dir: dir, network: network, kept: Installed(dir)}, nil
}

// Ready reports why containers cannot be used here, if they cannot.
func Ready() error {
	if _, err := exec.LookPath("podman"); err != nil {
		return errors.New("agents run commands in Podman containers, and Podman is not installed. Get it from https://podman.io, or start the job without shell commands")
	}
	// Says the same as podman info when something is wrong, but info also adds
	// up every image, which takes seconds.
	if _, err := podman(15*time.Second, "ps", "-q", "-n", "1"); err != nil {
		return fmt.Errorf("Podman is installed but not working: %w", err)
	}
	return nil
}

func podman(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var out, msg bytes.Buffer
	c := exec.CommandContext(ctx, "podman", args...)
	c.Stdout, c.Stderr, c.WaitDelay = &out, &msg, time.Second
	err := c.Run()
	if s := strings.TrimSpace(msg.String()); err != nil && s != "" {
		err = errors.New(s[strings.LastIndex(s, "\n")+1:])
	}
	return out.String(), err
}

// Clean removes the container and the volumes of a run.
func Clean(id string) error {
	if !idRe.MatchString(id) {
		return errors.New("not a run id")
	}
	if _, err := podman(time.Minute, "rm", "-f", "-i", "-t", "0", "styr-"+id); err != nil {
		return err
	}
	out, err := podman(time.Minute, "volume", "ls", "-q", "--filter", "name=^styr-"+id+"-")
	if names := strings.Fields(out); err == nil && len(names) > 0 {
		_, err = podman(5*time.Minute, append([]string{"volume", "rm", "-f"}, names...)...)
	}
	return err
}

// Registries an agent may fetch images from. An image name is also a message
// to the server it points at, so an agent does not get to pick the server.
var registries = map[string]bool{
	"docker.io": true, "ghcr.io": true, "quay.io": true, "mcr.microsoft.com": true, "public.ecr.aws": true,
	"registry.fedoraproject.org": true, "registry.access.redhat.com": true,
}

var imageRe = regexp.MustCompile(`^[a-z0-9]+(?:[._/-]+[a-z0-9]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]*)?(?:@sha256:[0-9a-f]{64})?$`)

// image turns what the agent asked for into a full name. Podman also accepts
// folders and archives on this machine as images; those do not get through.
func image(s string) (string, error) {
	if !imageRe.MatchString(s) || strings.Contains(s, "//") {
		return "", fmt.Errorf("%q is not an image name, use something like docker.io/library/node:24", s)
	}
	host, _, ok := strings.Cut(s, "/")
	switch {
	case !ok:
		return "docker.io/library/" + s, nil
	case registries[host]:
		return s, nil
	case strings.Contains(host, ".") || host == "localhost":
		return "", fmt.Errorf("images from %s are not allowed here, use docker.io, ghcr.io or quay.io", host)
	}
	return "docker.io/" + s, nil
}

// IsImage reports whether s names an image. Unlike image it lets a person pick
// any registry, and images they built themselves.
func IsImage(s string) bool { return imageRe.MatchString(s) && !strings.Contains(s, "//") }

// Folders package managers fill, and the file that says one will turn up.
var (
	always   = map[string]bool{"node_modules": true, ".venv": true, ".pnpm-store": true}
	manifest = map[string]string{"package.json": "node_modules", "pyproject.toml": ".venv", "requirements.txt": ".venv", "setup.py": ".venv", "composer.json": "vendor"}
)

// folders finds the dependency folders in a tree, both the ones that exist and
// the ones an install would create. Links are not followed.
func folders(root string) []string {
	found := map[string]bool{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !d.IsDir() {
			if dep := manifest[d.Name()]; dep != "" {
				found[path.Join(path.Dir(rel), dep)] = true
			}
			return nil
		}
		if always[d.Name()] {
			found[rel] = true
		}
		if found[rel] || d.Name() == ".git" {
			return filepath.SkipDir
		}
		return nil
	})
	out := []string{}
	for f := range found {
		if st, err := os.Lstat(filepath.Join(root, f)); err != nil || st.IsDir() {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := strings.Count(out[i], "/"), strings.Count(out[j], "/"); a != b {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}

// Installed lists the dependency folders that have something in them.
func Installed(root string) map[string]bool {
	out := map[string]bool{}
	for _, f := range folders(root) {
		if in, err := os.ReadDir(filepath.Join(root, f)); err == nil && len(in) > 0 {
			out[f] = true
		}
	}
	return out
}

// Sweep deletes dependency folders from a worktree, except the kept ones. It
// returns those that had something in them.
func Sweep(root string, kept map[string]bool) ([]string, error) {
	full := Installed(root)
	out := []string{}
	for _, f := range folders(root) {
		if kept[f] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, f)); err != nil {
			return out, err
		}
		if full[f] {
			out = append(out, f)
		}
	}
	return out, nil
}

// Podman gives a container its own resolver at this address and, after it, the
// name servers of this machine. A VPN often blocks those, and Alpine gives up
// on a name when any of them stays silent. The first one asks this machine,
// so it is enough.
const resolve = `if grep -qs '^nameserver 10\.0\.2\.3$' /etc/resolv.conf; then echo 'nameserver 10.0.2.3' > /etc/resolv.conf; fi 2>/dev/null; exec sh -c "$1"`

// args is the podman command line for one command.
func (b *Box) args(img, command string) []string {
	a := []string{"run", "--rm", "--replace", "--quiet", "--name", "styr-" + b.id,
		// Root in a rootless container is the person outside it, without any
		// of root's powers. Files written to the project get the right owner.
		"--user", "0:0", "--cap-drop", "all", "--security-opt", "no-new-privileges",
		// Lets SELinux systems read the project without relabelling it.
		"--security-opt", "label=disable",
		"--timeout", fmt.Sprint(int(limit.Seconds())), fmt.Sprintf("--http-proxy=%t", b.network)}
	if !b.network {
		a = append(a, "--network", "none")
	}
	a = append(a, "-w", work, "-v", b.dir+":"+work,
		// git runs in this folder afterwards and trusts this file.
		"-v", filepath.Join(b.dir, ".git")+":"+work+"/.git:ro",
		"-v", "styr-"+b.id+"-home:"+home)
	for _, e := range []string{"HOME=" + home,
		"GOPATH=" + home + "/go", "GOFLAGS=-buildvcs=false", // the repository itself is not in here
		"CARGO_HOME=" + home + "/cargo", "CARGO_TARGET_DIR=" + home + "/target",
		// pnpm would otherwise put its store next to the project.
		"npm_config_store_dir=" + home + "/pnpm", "pnpm_config_store_dir=" + home + "/pnpm"} {
		a = append(a, "-e", e)
	}
	n := 0
	for _, f := range folders(b.dir) {
		// A colon would be read as the end of the path. Sweep gets those.
		if b.kept[f] || strings.Contains(f, ":") || n == maxDeps {
			continue
		}
		n++
		sum := sha256.Sum256([]byte(f))
		a = append(a, "-v", "styr-"+b.id+"-"+hex.EncodeToString(sum[:6])+":"+work+"/"+f)
	}
	return append(a, "--entrypoint", "sh", img, "-c", resolve, "sh", command)
}

// Run executes a shell command in a fresh container. The text is for the agent.
func (b *Box) Run(ctx context.Context, img, command string) (text string, failed bool) {
	img, err := image(strings.TrimSpace(img))
	if err != nil {
		return err.Error(), true
	}
	if strings.TrimSpace(command) == "" {
		return "there is no command", true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	text, err = b.exec(ctx, img, command)
	note := func(s string) { text += "\n\n[" + s + "]" }
	swept, serr := Sweep(b.dir, b.kept)
	if len(swept) > 0 {
		note("styr deleted " + strings.Join(swept, ", ") + ", because dependencies do not go in the project folder. They get a volume when there is a manifest next to them before the command starts, such as package.json or pyproject.toml. Make sure there is one, then run the install again")
	}
	if serr != nil {
		note("could not clear dependencies out of the project folder: " + serr.Error())
	}
	return text, err != nil || len(swept) > 0 || serr != nil
}

// Test runs a command that a person chose, in an image they chose. The folder
// is thrown away afterwards, so whatever ends up in it does not matter.
func (b *Box) Test(ctx context.Context, img, command string) (text string, ok bool) {
	if !IsImage(img) {
		return fmt.Sprintf("%q is not an image name", img), false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	text, err := b.exec(ctx, img, command)
	return text, err == nil
}

// exec runs one command in a fresh container. Call it with mu held.
func (b *Box) exec(ctx context.Context, img, command string) (text string, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out tail
	c := exec.CommandContext(ctx, "podman", b.args(img, command)...)
	c.Stdout, c.Stderr, c.WaitDelay = &out, &out, 5*time.Second
	err = c.Run()
	if ctx.Err() != nil {
		// Killing podman does not stop the container.
		_, _ = podman(time.Minute, "rm", "-f", "-i", "-t", "0", "styr-"+b.id)
	}
	text = strings.TrimRight(out.String(), "\n")
	note := func(s string) { text = strings.TrimPrefix(text+"\n\n["+s+"]", "\n\n") }
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		note(fmt.Sprintf("stopped after %d minutes", int(limit.Minutes())))
	case ctx.Err() != nil:
		note("cancelled")
	case err != nil:
		note(err.Error())
	case text == "":
		text = "[done, no output]"
	}
	return text, err
}

// tail keeps the start and the end of a long output.
type tail struct {
	head, last []byte
	cut        bool
}

const headMax, lastMax = 6_000, 24_000

func (t *tail) Write(p []byte) (int, error) {
	n := len(p)
	if room := headMax - len(t.head); room > 0 {
		k := min(room, len(p))
		t.head, p = append(t.head, p[:k]...), p[k:]
	}
	t.last = append(t.last, p...)
	if len(t.last) > 2*lastMax {
		t.trim()
	}
	return n, nil
}

func (t *tail) trim() {
	if over := len(t.last) - lastMax; over > 0 {
		t.last = append(t.last[:0], t.last[over:]...)
		t.cut = true
	}
}

func (t *tail) String() string {
	t.trim()
	mid := ""
	if t.cut {
		mid = "\n[… output cut …]\n"
	}
	return strings.ToValidUTF8(string(t.head)+mid+string(t.last), "")
}
