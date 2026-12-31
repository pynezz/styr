package box

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// Server and Tool name what the agent sees.
const (
	Server = "styr"
	Tool   = "run"
)

func (b *Box) about() string {
	s := "Run a shell command in a throwaway Podman container. This is the only way to run commands here. " +
		"The project is mounted at " + work + ", which is also the working directory. " +
		"Every call starts a new container: only project files, dependency folders (node_modules, .venv, vendor for Composer) and $HOME are still there next time. " +
		"Python packages therefore belong in a .venv next to the manifest. System packages cannot be installed, so pick an image that has them. " +
		"There is no git repository inside. Commands are stopped after 10 minutes. "
	if b.network {
		return s + "The network is on, for downloading dependencies."
	}
	return s + "There is no network, so nothing can be downloaded except the image itself."
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string          `json:"protocolVersion"`
		RequestID       json.RawMessage `json:"requestId"`
		Name            string          `json:"name"`
		Arguments       struct {
			Image   string `json:"image"`
			Command string `json:"command"`
		} `json:"arguments"`
	} `json:"params"`
}

type object = map[string]any

// Serve speaks the Model Context Protocol over stdio until in is closed, and
// then stops whatever is still running.
func (b *Box) Serve(in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()

	var mu sync.Mutex // guards out and calls
	calls := map[string]context.CancelFunc{}
	enc := json.NewEncoder(out)
	send := func(id json.RawMessage, key string, v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(object{"jsonrpc": "2.0", "id": id, key: v})
	}
	fail := func(id json.RawMessage, code int, msg string) {
		send(id, "error", object{"code": code, "message": msg})
	}

	br := bufio.NewReader(in)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var r request
		if json.Unmarshal(line, &r) != nil {
			fail(json.RawMessage("null"), -32700, "could not read that")
			continue
		}
		if r.Method == "notifications/cancelled" {
			mu.Lock()
			if c := calls[string(r.Params.RequestID)]; c != nil {
				c()
			}
			mu.Unlock()
		}
		if r.ID == nil {
			continue // a notification
		}
		switch r.Method {
		case "initialize":
			send(r.ID, "result", object{"protocolVersion": r.Params.ProtocolVersion, "capabilities": object{"tools": object{}},
				"serverInfo": object{"name": Server, "version": "1"}})
		case "ping":
			send(r.ID, "result", object{})
		case "tools/list":
			send(r.ID, "result", object{"tools": []object{{"name": Tool, "description": b.about(),
				// It can only change the run's own copy of the project.
				"annotations": object{"destructiveHint": false, "openWorldHint": b.network},
				"inputSchema": object{"type": "object", "required": []string{"image", "command"}, "properties": object{
					"image":   object{"type": "string", "description": "Container image, for example docker.io/library/node:24. Use the one AGENTS.md names, if it does."},
					"command": object{"type": "string", "description": "Shell command, run with sh -c"},
				}}}}})
		case "tools/call":
			if r.Params.Name != Tool {
				fail(r.ID, -32602, "no such tool")
				continue
			}
			cctx, cancel := context.WithCancel(ctx)
			mu.Lock()
			calls[string(r.ID)] = cancel
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				text, failed := b.Run(cctx, r.Params.Arguments.Image, r.Params.Arguments.Command)
				mu.Lock()
				delete(calls, string(r.ID))
				mu.Unlock()
				cancel()
				send(r.ID, "result", object{"content": []object{{"type": "text", "text": text}}, "isError": failed})
			}()
		default:
			fail(r.ID, -32601, "not supported")
		}
	}
}
