package supply

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pynezz/styr/internal/gitx"
)

func TestCollectAndSBOM(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	files := map[string]string{
		"go.mod":            "module x\n\nrequire (\n\tgithub.com/a/b v1.2.3 // indirect\n)\nrequire c.dev/d v0.1.0\n",
		"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/@s/p":{"version":"1.0.0","license":"MIT","integrity":"sha512-z4PhNX7vuL3xVChQ1m2AB9Yg5AULVxXcg/SpIdNs6c5H0NE8XYXysP+DGNKHfuwvY7kxvUdBeoGlODJ6+SfaPg=="}}}`,
		"requirements.txt":  "flask==3.0.0\nrequests>=2\n",
		"Cargo.lock":        "[[package]]\nname = \"serde\"\nversion = \"1.0.0\"\n",
	}
	names := []string{}
	for n, b := range files {
		_ = os.WriteFile(filepath.Join(dir, n), []byte(b), 0o644)
		names = append(names, n)
	}
	r, _ := gitx.Open(dir)
	inv := Collect(r, names)
	if len(inv.Components) != 5 || len(inv.Gaps) != 1 {
		t.Fatalf("%+v", inv)
	}
	b, err := CycloneDX(r, inv, "1")
	if err != nil || !json.Valid(b) {
		t.Fatal(err)
	}
	if out := os.Getenv("SBOM_OUT"); out != "" {
		_ = os.WriteFile(out, b, 0o644)
	}
}

func TestVulnsAgainstStub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"vulns":[{"id":"GHSA-x"}]},{}]}`))
	}))
	defer srv.Close()
	old := OSVURL
	OSVURL = srv.URL
	defer func() { OSVURL = old }()
	v, err := Vulns(context.Background(), []Component{{Ecosystem: "npm", Name: "a", Version: "1"}, {Ecosystem: "golang", Name: "b", Version: "v1"}})
	if err != nil || len(v) != 1 || v[0].Package != "pkg:npm/a@1" {
		t.Fatal(v, err)
	}
}
