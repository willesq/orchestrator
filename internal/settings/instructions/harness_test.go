package instructions

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/willesq/orchestrator/internal/db"
	"github.com/willesq/orchestrator/internal/install"
	"github.com/willesq/orchestrator/internal/settings"
)

// TestMain keeps every test off the developer's own harness integration
// switch.
func TestMain(m *testing.M) {
	restore := install.SetInstructionsStateLoader(func() install.InstructionsState { return install.InstructionsState{} })
	code := m.Run()
	restore()
	os.Exit(code)
}

// TestDisabledInstructionsEndToEnd: while harness integration is disabled the
// watcher makes every orch instruction file load nothing, empties the managed
// block when the imports are to be removed, keeps personal text, and puts it
// all back when integration is turned on; install agrees at every step, and
// uninstall still removes orch's files.
func TestDisabledInstructionsEndToEnd(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	t.Setenv("ORCH_DATA_DIR", data)
	t.Setenv("ORCH_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	home := t.TempDir()
	// Gemini keeps this test off the claude CLI; the instruction units are
	// the same for every harness.
	gemini := install.Gemini{}
	units := gemini.Units(install.Bins{Orch: "/opt/orch/orch", OrchHook: "/opt/orch/orch-hook", Orchd: "/opt/orch/orchd"}, home)
	entry := filepath.Join(home, ".gemini", "GEMINI.md")
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("Personal rule\n@~/notes/mine.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := install.InstallPlan(gemini.Name(), units)
	backups := filepath.Join(data, "backups")
	if err := plan.Apply(io.Discard, backups); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reg, _ := settings.NewRegistry(New(home))
	svc := settings.NewService(settings.NewStore(conn), reg, install.BackupFunc(backups))
	ctx := context.Background()
	mods := mustModules(t)
	shared := install.SharedPolicyPath(home)
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	setState := func(st install.InstructionsState) {
		t.Helper()
		t.Cleanup(install.SetInstructionsStateLoader(func() install.InstructionsState { return st }))
		svc.Sync(ctx)
		if n, err := plan.Pending(); err != nil || n != 0 {
			t.Fatalf("%+v: install disagrees with the watcher: %d pending, %v", st, n, err)
		}
		if got := read(entry); !strings.HasPrefix(got, "Personal rule\n@~/notes/mine.md\n") {
			t.Fatalf("%+v: personal text changed:\n%s", st, got)
		}
	}
	on := read(entry)
	sharedBody := read(shared)
	if !strings.Contains(on, importLine(home, mods[0].Slug)) || sharedBody == install.DisabledFileBody {
		t.Fatalf("install did not wire the instructions:\n%s", on)
	}

	setState(install.InstructionsState{Disabled: true})
	if read(entry) != on {
		t.Errorf("ignore changed the managed block:\n%s", read(entry))
	}
	for _, path := range []string{shared, install.ModulePath(home, mods[0].Slug), install.PolicyFiles(home)[1].Path} {
		if read(path) != install.DisabledFileBody {
			t.Errorf("%s still loads: %q", path, read(path))
		}
	}

	setState(install.InstructionsState{Disabled: true, RemoveImports: true})
	got := read(entry)
	if strings.Contains(got, "@"+shared) || strings.Contains(got, importLine(home, mods[0].Slug)) ||
		!strings.Contains(got, "<!-- BEGIN orchestrator-managed -->\n<!-- END orchestrator-managed -->") {
		t.Errorf("remove left imports in the block:\n%s", got)
	}

	setState(install.InstructionsState{})
	if read(entry) != on || read(shared) != sharedBody || read(install.ModulePath(home, mods[0].Slug)) != mods[0].Body {
		t.Errorf("turning on did not restore the instructions:\n%s", read(entry))
	}

	// Uninstalled while disabled, orch's files still go.
	setState(install.InstructionsState{Disabled: true, RemoveImports: true})
	if err := install.UninstallPlan(gemini.Name(), units, true).Apply(io.Discard, backups); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared, install.ModulePath(home, mods[0].Slug)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s left after uninstall: %v", path, err)
		}
	}
	if got := read(entry); strings.Contains(got, "orchestrator-managed") || !strings.HasPrefix(got, "Personal rule\n") {
		t.Errorf("uninstall left the block or lost personal text:\n%s", got)
	}
}

// TestEnforceRefusesSymlinkedPolicyFiles: a policy file planted as a
// symlink is never written through, disabled or not.
func TestEnforceRefusesSymlinkedPolicyFiles(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(codex), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codex, []byte("<!-- BEGIN orchestrator-managed -->\n<!-- END orchestrator-managed -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shared := install.SharedPolicyPath(home)
	victim := filepath.Join(home, "victim")
	if err := os.WriteFile(victim, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(shared), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, shared); err != nil {
		t.Fatal(err)
	}
	p := New(home).WithState(func() install.InstructionsState { return install.InstructionsState{Disabled: true} })
	files, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Enforce(files, func(string, string) (bool, bool) { return false, false })
	if err == nil || !strings.Contains(err.Error(), shared) {
		t.Fatalf("symlinked shared policy not reported: %v", err)
	}
	if _, wrote := c.Write[shared]; wrote {
		t.Fatal("wrote through a symlinked shared policy")
	}
	if b, _ := os.ReadFile(victim); string(b) != "mine" {
		t.Fatal("the link's target changed")
	}
}

// TestEnforceLeavesEditedPolicyWhileOn: on, the watcher never rewrites a
// hand-edited shared policy (orch install repairs it); it only restores one
// its disabled state replaced.
func TestEnforceLeavesEditedPolicyWhileOn(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex", "AGENTS.md")
	shared := install.SharedPolicyPath(home)
	for path, body := range map[string]string{
		codex:  "<!-- BEGIN orchestrator-managed -->\n<!-- END orchestrator-managed -->\n",
		shared: "my own edit\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := New(home)
	none := func(string, string) (bool, bool) { return false, false }
	files, err := p.Read()
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Enforce(files, none)
	if err != nil {
		t.Fatal(err)
	}
	if _, wrote := c.Write[shared]; wrote {
		t.Fatal("the watcher overwrote a hand-edited shared policy while on")
	}
	files[shared] = []byte(install.DisabledFileBody)
	c, err = p.Enforce(files, none)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Write[shared]; len(got) == 0 || string(got) == install.DisabledFileBody {
		t.Fatalf("the disabled shared policy was not restored: %q", got)
	}
}
