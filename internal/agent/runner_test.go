package agent

import (
	"slices"
	"strings"
	"testing"
)

// Whatever an agent may do, it does not get a shell on this machine that can
// install something.
func TestCommandsOnlyRunInContainers(t *testing.T) {
	boxed := []string{`/opt/my "styr"`, "box", "-network", "0123456789ab", "/tree"}
	for _, k := range Kinds {
		for _, commands := range []bool{false, true} {
			o := Options{Kind: k.ID, Commands: commands}
			c, err := command(Runner{ID: "claude"}, k, o, Route{}, boxed, nil)
			if err != nil {
				t.Fatal(err)
			}
			tools := strings.Split(c.Args[slices.Index(c.Args, "--tools")+1], ",")
			if slices.Contains(tools, "Bash") {
				t.Errorf("%s: claude has a shell on this machine", k.ID)
			}
			line := strings.Join(c.Args, " ")
			if strings.Contains(line, "mcp__styr__run") != commands || strings.Contains(line, `{"mcpServers":{"styr":{"args":["box","-network","0123456789ab","/tree"],"command":"/opt/my \"styr\""}}}`) != commands {
				t.Errorf("%s, commands %t: %s", k.ID, commands, line)
			}

			if c, err = command(Runner{ID: "codex"}, k, o, Route{}, boxed, []string{"/tree", "/my repo", "/my repo"}); err != nil {
				t.Fatal(err)
			}
			line = strings.Join(c.Args, " ")
			if !strings.Contains(line, "network_access=false") || strings.Contains(line, `mcp_servers.styr.command="/opt/my \"styr\""`) != commands {
				t.Errorf("%s, commands %t: %s", k.ID, commands, line)
			}
			// Nothing the repository or the person has set up comes along.
			for _, want := range []string{"--ignore-user-config", "features.apps=false", "features.plugins=false", `projects={"/tree"={trust_level="untrusted"},"/my repo"={trust_level="untrusted"}}`} {
				if !slices.Contains(c.Args, want) {
					t.Errorf("%s: codex runs without %s", k.ID, want)
				}
			}
		}
	}
}

func TestEveryAgentIsToldAboutContainers(t *testing.T) {
	for _, k := range Kinds {
		p := (&Manager{}).Prompt(k, Options{}, "")
		if !strings.Contains(p, "Never install dependencies") || !strings.Contains(p, "Podman") {
			t.Errorf("%s was not told", k.ID)
		}
	}
}
