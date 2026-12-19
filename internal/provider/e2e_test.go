package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The end-to-end test builds the provider, points a real tofu at it with
// dev_overrides and drives it against the httptest fake. It runs only with
// TF_HINDSIGHT_E2E=1 and tofu on PATH:
//
//	TF_HINDSIGHT_E2E=1 go test ./internal/provider -run E2E -v

type tofuEnv struct {
	t   *testing.T
	bin string
	env []string
}

func newTofuEnv(t *testing.T, endpoint string) *tofuEnv {
	t.Helper()
	if os.Getenv("TF_HINDSIGHT_E2E") != "1" {
		t.Skip("set TF_HINDSIGHT_E2E=1 to run the tofu end-to-end test")
	}
	bin, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("tofu is not on PATH")
	}
	pluginDir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(pluginDir, "terraform-provider-hindsight"), ".")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the provider: %v\n%s", err, out)
	}
	rc := filepath.Join(t.TempDir(), "dev.tofurc")
	cfg := fmt.Sprintf("provider_installation {\n  dev_overrides {\n    %q = %q\n  }\n  direct {}\n}\n",
		"registry.opentofu.org/theseus/hindsight", pluginDir)
	if err := os.WriteFile(rc, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+rc,
		"TF_IN_AUTOMATION=1",
		"CHECKPOINT_DISABLE=1",
		"HINDSIGHT_ENDPOINT="+endpoint,
		"HINDSIGHT_API_KEY="+testKey,
	)
	return &tofuEnv{t: t, bin: bin, env: env}
}

// workspace is one tofu root module with its own state.
type workspace struct {
	*tofuEnv
	dir string
}

func (e *tofuEnv) workspace() *workspace {
	return &workspace{tofuEnv: e, dir: e.t.TempDir()}
}

// bankBlock writes the module: one bank and its config.
func (w *workspace) write(bank string, allowDestroy bool, overrides map[string]string) {
	w.t.Helper()
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("terraform {\n  required_providers {\n    hindsight = { source = \"registry.opentofu.org/theseus/hindsight\" }\n  }\n}\n\n")
	b.WriteString("provider \"hindsight\" {}\n\n")
	fmt.Fprintf(&b, "resource \"hindsight_bank\" \"b\" {\n  bank_id       = %q\n  allow_destroy = %t\n}\n\n", bank, allowDestroy)
	b.WriteString("resource \"hindsight_bank_config\" \"c\" {\n  bank_id = hindsight_bank.b.bank_id\n  overrides = {\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "    %s = jsonencode(%s)\n", k, overrides[k])
	}
	b.WriteString("  }\n}\n")
	if err := os.WriteFile(filepath.Join(w.dir, "main.tf"), []byte(b.String()), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// run returns tofu's exit code and combined output; it fails the test only
// when tofu could not be started.
func (w *workspace) run(args ...string) (int, string) {
	w.t.Helper()
	cmd := exec.Command(w.bin, append(args, "-no-color")...)
	cmd.Dir = w.dir
	cmd.Env = w.env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), out.String()
	}
	if err != nil {
		w.t.Fatalf("tofu %v: %v", args, err)
	}
	return 0, out.String()
}

func (w *workspace) mustRun(args ...string) string {
	w.t.Helper()
	code, out := w.run(args...)
	if code != 0 {
		w.t.Fatalf("tofu %v exited %d:\n%s", args, code, out)
	}
	return out
}

type change struct {
	Address string `json:"address"`
	Change  struct {
		Actions []string       `json:"actions"`
		Before  map[string]any `json:"before"`
		After   map[string]any `json:"after"`
	} `json:"change"`
}

// plan runs a plan and returns the changes that are not no-ops.
func (w *workspace) plan() []change {
	w.t.Helper()
	code, out := w.run("plan", "-input=false", "-detailed-exitcode", "-out=tfplan")
	if code != 0 && code != 2 {
		w.t.Fatalf("plan exited %d:\n%s", code, out)
	}
	js := w.mustRun("show", "-json", "tfplan")
	var p struct {
		ResourceChanges []change `json:"resource_changes"`
	}
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		w.t.Fatalf("plan json: %v", err)
	}
	var out2 []change
	for _, c := range p.ResourceChanges {
		if len(c.Change.Actions) == 1 && (c.Change.Actions[0] == "no-op" || c.Change.Actions[0] == "read") {
			continue
		}
		out2 = append(out2, c)
	}
	if (code == 0) != (len(out2) == 0) {
		w.t.Fatalf("plan exit code %d disagrees with changes %v:\n%s", code, out2, out)
	}
	return out2
}

func (w *workspace) apply() string {
	w.t.Helper()
	return w.mustRun("apply", "-input=false", "-auto-approve")
}

func overridesOf(t *testing.T, m map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	raw, _ := m["overrides"].(map[string]any)
	for k, v := range raw {
		out[k] = v.(string)
	}
	return out
}

func wantOverrides(t *testing.T, f *fake, bank string, want map[string]string) {
	t.Helper()
	got := f.overrides(bank)
	if len(got) != len(want) {
		t.Fatalf("bank %s overrides = %v, want %v", bank, got, want)
	}
	for k, v := range want {
		if !jsonEqual([]byte(got[k]), []byte(v)) {
			t.Fatalf("bank %s overrides[%s] = %s, want %s (all: %v)", bank, k, got[k], v, got)
		}
	}
}

func wantNoChanges(t *testing.T, w *workspace, step string) {
	t.Helper()
	if cs := w.plan(); len(cs) != 0 {
		t.Fatalf("%s: want no changes, plan has %+v", step, cs)
	}
}

func TestE2ELifecycle(t *testing.T) {
	f, srv := newFakeServer(t)
	w := newTofuEnv(t, srv.URL).workspace()
	const bank = "example-helper"
	cfg := map[string]string{
		"retain_mission":      `"Keep decisions and their reasons."`,
		"disposition_empathy": `4`,
		"entity_labels":       `[{key = "topic", values = ["a", "b"]}]`,
	}

	// Plan and apply with no init: the dev override serves the provider.
	w.write(bank, false, cfg)
	if cs := w.plan(); len(cs) != 2 {
		t.Fatalf("first plan: want 2 creates, got %+v", cs)
	}
	w.apply()
	wantOverrides(t, f, bank, map[string]string{
		"enable_observations": `true`,
		"retain_mission":      `"Keep decisions and their reasons."`,
		"disposition_empathy": `4`,
		"entity_labels":       `[{"key":"topic","values":["a","b"]}]`,
	})
	wantNoChanges(t, w, "after first apply")

	// Another writer's key appears: still no changes, and it stays put.
	f.set(bank, "retain_chunk_size", `3000`)
	wantNoChanges(t, w, "after an unmanaged key appears")

	// A control-panel edit to a managed key shows as exactly that drift.
	f.set(bank, "retain_mission", `"edited in the panel"`)
	cs := w.plan()
	if len(cs) != 1 || cs[0].Address != "hindsight_bank_config.c" || cs[0].Change.Actions[0] != "update" {
		t.Fatalf("drift plan: %+v", cs)
	}
	before, after := overridesOf(t, cs[0].Change.Before), overridesOf(t, cs[0].Change.After)
	for k := range cfg {
		if k == "retain_mission" {
			continue
		}
		if before[k] != after[k] {
			t.Fatalf("drift plan touches %s: %q -> %q", k, before[k], after[k])
		}
	}
	if before["retain_mission"] != `"edited in the panel"` || after["retain_mission"] != `"Keep decisions and their reasons."` {
		t.Fatalf("drift plan retain_mission: %q -> %q", before["retain_mission"], after["retain_mission"])
	}
	w.apply()
	if got := f.overrides(bank)["retain_mission"]; got != `"Keep decisions and their reasons."` {
		t.Fatalf("drift not repaired: %s", got)
	}
	wantNoChanges(t, w, "after repairing drift")

	// Removing a key from the configuration clears it on the bank.
	delete(cfg, "disposition_empathy")
	w.write(bank, false, cfg)
	w.apply()
	wantOverrides(t, f, bank, map[string]string{
		"enable_observations": `true`,
		"retain_mission":      `"Keep decisions and their reasons."`,
		"entity_labels":       `[{"key":"topic","values":["a","b"]}]`,
		"retain_chunk_size":   `3000`,
	})
	wantNoChanges(t, w, "after clearing a key")

	// Destroy is refused while allow_destroy is false.
	code, out := w.run("destroy", "-input=false", "-auto-approve")
	if code == 0 || !strings.Contains(out, "Bank destroy refused") {
		t.Fatalf("destroy without allow_destroy exited %d:\n%s", code, out)
	}
	if !f.has(bank) || f.deletes != 0 {
		t.Fatalf("bank deleted despite the guard")
	}
	if got := f.overrides(bank)["retain_chunk_size"]; got != `3000` {
		t.Fatalf("unmanaged key touched by the refused destroy: %v", f.overrides(bank))
	}

	// With allow_destroy applied first, destroy deletes the bank.
	w.write(bank, true, cfg)
	w.apply()
	w.mustRun("destroy", "-input=false", "-auto-approve")
	if f.has(bank) || f.deletes != 1 {
		t.Fatalf("bank not deleted: deletes %d", f.deletes)
	}
}

func TestE2EImport(t *testing.T) {
	f, srv := newFakeServer(t)
	w := newTofuEnv(t, srv.URL).workspace()
	const bank = "example-imported"
	f.banks[bank] = map[string]json.RawMessage{
		"retain_mission":      json.RawMessage(`"old mission"`),
		"reflect_mission":     json.RawMessage(`"Answer plainly."`),
		"retain_chunk_size":   json.RawMessage(`3000`),
		"enable_observations": json.RawMessage(`true`),
	}
	w.write(bank, false, map[string]string{
		"retain_mission":  `"new mission"`,
		"reflect_mission": `"Answer plainly."`,
	})
	w.mustRun("import", "-input=false", "hindsight_bank.b", bank)
	w.mustRun("import", "-input=false", "hindsight_bank_config.c", bank)

	// The first plan only adds the configured keys and clears nothing.
	cs := w.plan()
	if len(cs) != 1 || cs[0].Address != "hindsight_bank_config.c" || cs[0].Change.Actions[0] != "update" {
		t.Fatalf("plan after import: %+v", cs)
	}
	if before := overridesOf(t, cs[0].Change.Before); len(before) != 0 {
		t.Fatalf("import managed keys already: %v", before)
	}
	after := overridesOf(t, cs[0].Change.After)
	if len(after) != 2 || after["retain_mission"] != `"new mission"` {
		t.Fatalf("plan after import, overrides after: %v", after)
	}
	w.apply()
	wantOverrides(t, f, bank, map[string]string{
		"retain_mission":      `"new mission"`,
		"reflect_mission":     `"Answer plainly."`,
		"retain_chunk_size":   `3000`,
		"enable_observations": `true`,
	})
	wantNoChanges(t, w, "after the first apply on an imported bank")
	if f.deletes != 0 {
		t.Fatal("import deleted something")
	}
}
