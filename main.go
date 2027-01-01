// styr is a local dashboard and commit guard for projects that people and
// coding agents work on together.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/box"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
	"github.com/pynezz/styr/internal/project"
	"github.com/pynezz/styr/internal/server"
	"github.com/pynezz/styr/internal/supply"
)

var version = "0.5.1"

const usage = `styr: project dashboard and commit guard for people and agents

  styr                      open the dashboard, or start a new project here
  styr init                 add missing project files and the commit guard,
                            without opening anything
  styr serve [-addr a] [-no-open]

  styr guard add [-label l] [-regex] [-word] [-case] [-global]
                            read a private term from the terminal (not argv)
  styr guard list           list terms by label
  styr guard rm <id>        remove a term
  styr guard check [-all | -range A..B]
  styr guard install | uninstall

  styr task list | add <title> | move <id> <status>
  styr sbom [-o file]       CycloneDX 1.7 SBOM
  styr facts [-o file]      technical fact sheet
  styr audit [-vulns]       local security checks, -vulns also asks osv.dev
  styr run <kind> [-runner claude] [-commands] [-network] <job>
                            run an agent on an isolated branch. Its shell
                            commands run in Podman, never on this machine

Every command takes -C <dir> to work on another repository.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		if !errors.Is(err, errSilent) {
			fmt.Fprintln(os.Stderr, "styr:", err)
		}
		os.Exit(1)
	}
}

var errSilent = errors.New("")

func run(args []string) error {
	dir := "."
	if len(args) > 1 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	if len(args) > 1 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "version":
		fmt.Println("styr", version)
		return nil
	case "init":
		return initCmd(dir)
	case "box":
		// Started by agents. It must not run git: the folder is theirs.
		return boxCmd(args)
	}
	repo, err := gitx.Open(dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		if cmd == "serve" {
			return serve(nil, nil, dir, args)
		}
		return fmt.Errorf("%w (run `styr` to start a project there)", err)
	}
	if err != nil {
		return err
	}
	store, err := guard.Open(repo)
	if err != nil {
		return err
	}
	switch cmd {
	case "serve":
		return serve(repo, store, dir, args)
	case "guard":
		return guardCmd(store, args)
	case "hook":
		return hook(repo, store, args)
	case "task":
		return taskCmd(repo, args)
	case "sbom", "facts", "audit":
		return supplyCmd(repo, cmd, args)
	case "run":
		return runCmd(repo, store, args)
	}
	fmt.Fprint(os.Stderr, usage)
	return errSilent
}

func boxCmd(args []string) error {
	fs := flag.NewFlagSet("box", flag.ContinueOnError)
	network := fs.Bool("network", false, "let commands download things")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("styr starts this one itself, when an agent may run commands")
	}
	b, err := box.New(fs.Arg(0), fs.Arg(1), *network)
	if err != nil {
		return err
	}
	return b.Serve(os.Stdin, os.Stdout)
}

func self() string {
	p, err := os.Executable()
	if err != nil {
		return "styr"
	}
	return p
}

func initCmd(dir string) error {
	repo, err := gitx.Open(dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		if repo, err = gitx.Create(dir); err == nil {
			fmt.Println("Created a new git repository.")
		}
	}
	if err != nil {
		return err
	}
	made, err := project.Init(repo)
	for _, m := range made {
		fmt.Println("  +", m)
	}
	if err != nil {
		return err
	}
	store, err := guard.Open(repo)
	if err != nil {
		return err
	}
	if err := store.Install(self()); err != nil {
		return err
	}
	fmt.Println("Commit guard installed. Add private terms with `styr guard add`, then run `styr`.")
	return nil
}

// serve opens the dashboard. Without a repo it asks what the project is first.
func serve(repo *gitx.Repo, store *guard.Store, dir string, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:4173", "loopback address to listen on")
	noOpen := fs.Bool("no-open", false, "do not open a browser")
	_ = fs.Parse(args)
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("styr only listens on loopback; use an SSH tunnel to reach it from elsewhere")
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		// The default port is taken, most likely by another project.
		set := false
		fs.Visit(func(f *flag.Flag) { set = set || f.Name == "addr" })
		if set {
			return err
		}
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return err
		}
	}
	token, err := server.NewToken()
	if err != nil {
		return err
	}
	var s *server.Server
	if repo == nil {
		if dir, err = filepath.Abs(dir); err != nil {
			return err
		}
		s = server.NewWaiting(dir, token, version, self())
	} else {
		agents, err := agent.NewManager(repo)
		if err != nil {
			return err
		}
		dir = repo.Dir
		s = &server.Server{Repo: repo, Store: store, Agents: agents, Token: token, Version: version, Bin: self()}
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	url := "http://" + ln.Addr().String() + "/?token=" + token
	fmt.Printf("styr %s is serving %s\n\n  %s\n\nCtrl+C to stop.\n", version, dir, url)
	if !*noOpen {
		openBrowser(url)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	err = srv.Serve(ln)
	s.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func openBrowser(url string) {
	name := "xdg-open"
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		return
	}
	c := exec.Command(name, url)
	if c.Start() == nil {
		go func() { _ = c.Wait() }()
	}
}

func readSecret(prompt string) (string, error) {
	st, _ := os.Stdin.Stat()
	tty := st != nil && st.Mode()&os.ModeCharDevice != 0
	stty := func(a string) error {
		c := exec.Command("stty", a)
		c.Stdin = os.Stdin
		return c.Run()
	}
	if tty {
		fmt.Fprint(os.Stderr, prompt)
		if stty("-echo") == nil {
			defer func() { _ = stty("echo"); fmt.Fprintln(os.Stderr) }()
		}
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", errors.New("no term given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func guardCmd(store *guard.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("guard needs a subcommand: add, list, rm, check, install, uninstall")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("guard "+sub, flag.ExitOnError)
	switch sub {
	case "add":
		label := fs.String("label", "", "name shown in messages")
		re := fs.Bool("regex", false, "the term is a regular expression")
		word := fs.Bool("word", false, "match whole words only")
		cs := fs.Bool("case", false, "match case")
		global := fs.Bool("global", false, "apply to every project")
		_ = fs.Parse(args)
		if fs.NArg() > 0 {
			return errors.New("do not pass the term as an argument, it would land in your shell history")
		}
		v, err := readSecret("Private term (hidden): ")
		if err != nil {
			return err
		}
		t, err := store.Add(guard.Term{Value: v, Label: *label, Regex: *re, Word: *word, Case: *cs}, *global)
		if err != nil {
			return err
		}
		fmt.Printf("Guarding %q (id %s, %s).\n", t.Label, t.ID, t.Scope)
	case "list":
		terms, err := store.Terms()
		if err != nil {
			return err
		}
		for _, t := range terms {
			if t.Scope != "builtin" {
				fmt.Printf("%-24s %-8s %s\n", t.Label, t.Scope, t.ID)
			}
		}
	case "rm":
		if len(args) != 1 {
			return errors.New("usage: styr guard rm <id>")
		}
		return store.Delete(args[0])
	case "check":
		all := fs.Bool("all", false, "scan every file in the project")
		rng := fs.String("range", "", "scan commits, for example main..HEAD")
		_ = fs.Parse(args)
		var found []guard.Finding
		var err error
		switch {
		case *all:
			found, err = store.All()
		case *rng != "":
			if strings.HasPrefix(*rng, "-") {
				return errors.New("bad range")
			}
			found, err = store.Range(*rng)
		default:
			found, err = store.Staged()
		}
		if err != nil {
			return err
		}
		if len(found) > 0 {
			report(found)
			return errSilent
		}
		fmt.Println("Clean.")
	case "install":
		if err := store.Install(self()); err != nil {
			return err
		}
		fmt.Println("Commit guard installed.")
	case "uninstall":
		return store.Uninstall()
	default:
		return fmt.Errorf("unknown guard subcommand %q", sub)
	}
	return nil
}

func report(found []guard.Finding) {
	fmt.Fprintf(os.Stderr, "\nstyr: private terms found (%d)\n\n", len(found))
	for _, f := range found {
		where := fmt.Sprintf("%s:%d", f.Path, f.Line)
		if f.Line == 0 {
			where = f.Path + " (file name)"
		}
		if f.Commit != "" {
			where += " in " + f.Commit[:10]
		}
		// The path itself may contain the term.
		if f.Line == 0 {
			where = "a file name"
		}
		fmt.Fprintf(os.Stderr, "  [%s] %s\n      %s\n", f.Label, where, f.Excerpt)
	}
	fmt.Fprintln(os.Stderr)
}

// resolve asks about each finding on the terminal. It returns true if any file
// was changed.
func resolve(store *guard.Store, found []guard.Finding) (fixed, allClear bool) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, false
	}
	defer tty.Close()
	in := bufio.NewReader(tty)
	allClear = true
	done := map[string]bool{} // files already rewritten for a term
	for _, f := range found {
		if done[f.Path+"\x00"+f.TermID] {
			continue
		}
		fmt.Fprintf(tty, "[%s] %s:%d\n    %s\n", f.Label, f.Path, f.Line, f.Excerpt)
		fmt.Fprint(tty, "  [a]llow line  [f]allow in file  [m]ask  [r]emove text  [l] remove line  [q]uit: ")
		ans, err := in.ReadString('\n')
		if err != nil {
			return fixed, false
		}
		switch strings.ToLower(strings.TrimSpace(ans)) {
		case "a":
			err = store.AllowFinding(f, false, "")
		case "f":
			err = store.AllowFinding(f, true, "")
		case "m", "r", "l":
			mode := map[string]string{"m": guard.Mask, "r": guard.Remove, "l": guard.RemoveLine}[strings.ToLower(strings.TrimSpace(ans))]
			if _, err = store.Fix(f, mode); err == nil {
				fixed, done[f.Path+"\x00"+f.TermID] = true, true
			}
		default:
			return fixed, false
		}
		if err != nil {
			fmt.Fprintln(tty, "  ", err)
			allClear = false
		}
	}
	return fixed, allClear
}

const zero = "0000000000000000000000000000000000000000"

func hook(repo *gitx.Repo, store *guard.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("hook needs a name")
	}
	block := func(found []guard.Finding, hint string) error {
		if len(found) == 0 {
			return nil
		}
		report(found)
		fmt.Fprintln(os.Stderr, "styr: blocked.", hint)
		return errSilent
	}
	switch args[0] {
	case "pre-commit", "pre-merge-commit":
		found, err := store.Staged()
		if err != nil || len(found) == 0 {
			return err
		}
		report(found)
		fixed, clear := resolve(store, found)
		if clear {
			if found, err = store.Staged(); err != nil {
				return err
			}
			if len(found) == 0 && !fixed {
				return nil
			}
			if len(found) == 0 {
				fmt.Fprintln(os.Stderr, "styr: files were changed. Check `git diff --cached`, then commit again.")
				return errSilent
			}
		}
		fmt.Fprintln(os.Stderr, "styr: commit blocked. Fix it here, on the dashboard's Guard page, or by hand.")
		return errSilent
	case "commit-msg":
		if len(args) < 2 {
			return errors.New("commit-msg needs the message file")
		}
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		var keep []byte
		for _, l := range bytes.Split(b, []byte("\n")) {
			if bytes.HasPrefix(l, []byte("# ------------------------ >8")) {
				break
			}
			if !bytes.HasPrefix(l, []byte("#")) {
				keep = append(append(keep, l...), '\n')
			}
		}
		found, err := store.Text(guard.MessagePath, keep)
		if err != nil {
			return err
		}
		return block(found, "Reword the commit message.")
	case "pre-push":
		sc := bufio.NewScanner(os.Stdin)
		var found []guard.Finding
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) != 4 || strings.Trim(f[1], "0") == "" { // deleting a ref
				continue
			}
			local, remoteRef, remote := f[1], f[2], f[3]
			names, err := store.Text("(ref name)", []byte(remoteRef))
			if err != nil {
				return err
			}
			found = append(found, names...)
			if kind, _ := repo.Line("cat-file", "-t", local); kind == "tag" {
				body, err := repo.Bytes("cat-file", "tag", local)
				if err != nil {
					return err
				}
				msg, err := store.Text("(tag message)", body)
				if err != nil {
					return err
				}
				found = append(found, msg...)
			}
			rng := []string{local, "--not", "--remotes"}
			if remote != zero && strings.Trim(remote, "0") != "" {
				if _, err := repo.Line("cat-file", "-e", remote+"^{commit}"); err == nil {
					rng = []string{remote + ".." + local}
				}
			}
			r, err := store.Range(rng...)
			if err != nil {
				return err
			}
			found = append(found, r...)
		}
		if err := sc.Err(); err != nil {
			return err
		}
		return block(found, "These commits were not pushed. Rewrite them, or allow the findings on the Guard page.")
	}
	return fmt.Errorf("unknown hook %q", args[0])
}

func taskCmd(repo *gitx.Repo, args []string) error {
	if len(args) == 0 || args[0] == "list" {
		b, err := project.ReadBoard(repo)
		for _, t := range b.Tasks {
			if !t.Completed {
				fmt.Printf("%-10s %-14s %s\n", t.ID, t.Status, t.Title)
			}
		}
		return err
	}
	switch {
	case args[0] == "add" && len(args) > 1:
		t, err := project.CreateTask(repo, project.NewTask{Title: strings.Join(args[1:], " ")})
		if err == nil {
			fmt.Println(t.ID, t.Path)
		}
		return err
	case args[0] == "move" && len(args) > 2:
		status := strings.Join(args[2:], " ")
		_, err := project.UpdateTask(repo, args[1], project.Patch{Status: &status})
		return err
	}
	return errors.New("usage: styr task list | add <title> | move <id> <status>")
}

func output(path string, b []byte) error {
	if path == "" {
		_, err := os.Stdout.Write(append(bytes.TrimRight(b, "\n"), '\n'))
		return err
	}
	return gitx.WriteFile(path, b, 0o644)
}

func supplyCmd(repo *gitx.Repo, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	out := fs.String("o", "", "write to file")
	vulns := fs.Bool("vulns", false, "ask osv.dev about known vulnerabilities (sends package names and versions)")
	_ = fs.Parse(args)
	files, err := repo.Files()
	if err != nil {
		return err
	}
	inv := supply.Collect(repo, files)
	switch cmd {
	case "sbom":
		b, err := supply.CycloneDX(repo, inv, version)
		if err != nil {
			return err
		}
		return output(*out, b)
	case "facts":
		return output(*out, []byte(supply.FactSheet(repo, files, inv)))
	}
	issues := supply.Audit(repo, files, inv)
	for _, i := range issues {
		fmt.Printf("%-8s %s", i.Severity, i.Title)
		if i.Where != "" {
			fmt.Printf("  (%s)", i.Where)
		}
		fmt.Println()
	}
	n := 0
	if *vulns {
		v, err := supply.Vulns(context.Background(), inv.Components)
		if err != nil {
			return err
		}
		for _, x := range v {
			fmt.Printf("vuln     %s  %s\n", x.ID, x.Package)
		}
		n = len(v)
	}
	fmt.Printf("\n%d findings, %d known vulnerabilities, %d components.\n", len(issues), n, len(inv.Components))
	for _, i := range issues {
		if i.Severity != "warning" {
			return errSilent
		}
	}
	if n > 0 {
		return errSilent
	}
	return nil
}

func runCmd(repo *gitx.Repo, store *guard.Store, args []string) error {
	if len(args) == 0 {
		ids := []string{}
		for _, k := range agent.Kinds {
			ids = append(ids, k.ID)
		}
		return fmt.Errorf("usage: styr run <%s> [flags] <job>", strings.Join(ids, "|"))
	}
	kind := args[0]
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	runner := fs.String("runner", "claude", "claude, codex or a name from runners.json")
	model := fs.String("model", "", "model override")
	level := fs.String("level", "", "light, normal or heavy, which picks the model (default: by the kind of job)")
	task := fs.String("task", "", "task id to work on")
	commands := fs.Bool("commands", false, "allow shell commands, each in a Podman container")
	network := fs.Bool("network", false, "same, and let them download dependencies")
	budget := fs.Float64("budget", 0, "spend limit in USD (claude)")
	_ = fs.Parse(args[1:])
	o := agent.Options{Kind: kind, Runner: *runner, Model: *model, Level: *level, TaskID: *task, Commands: *commands, Network: *network, BudgetUSD: *budget, Prompt: strings.Join(fs.Args(), " ")}
	if o.Prompt == "" && o.TaskID != "" {
		o.Prompt = "Complete task " + o.TaskID + "."
	}
	m, err := agent.NewManager(repo)
	if err != nil {
		return err
	}
	extra, err := server.Context(repo, m, o)
	if err != nil {
		return err
	}
	run, err := m.Start(o, store.Redact(extra))
	if err != nil {
		return err
	}
	fmt.Println("Run", run.ID, "started. Ctrl+C stops it.")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() { m.Wait(); close(done) }()
	select {
	case <-sig:
		m.Close()
	case <-done:
	}
	r, err := m.Get(run.ID)
	if err != nil {
		return err
	}
	fmt.Printf("\n%s\n\n%s %s\n", r.Result, r.Status, r.Note)
	if r.Status == agent.Review {
		fmt.Printf("Review with: git diff %s..%s\n", r.Base[:10], r.Branch)
	}
	if r.Status == agent.Failed || r.Status == agent.Blocked {
		return errSilent
	}
	return nil
}
