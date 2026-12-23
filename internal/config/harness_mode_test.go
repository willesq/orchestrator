package config

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/willesq/orchestrator/internal/db"
)

// TestHarnessModeField: harness integration is on by default, and the switch
// is a sensitive enum each short-lived process reads fresh.
func TestHarnessModeField(t *testing.T) {
	f, ok := FieldFor(KeyHarnessMode)
	if !ok {
		t.Fatal("harness.mode is not a setting")
	}
	if f.Type != TypeEnum || !f.Sensitive || !f.Live || f.Hidden || f.Section != SectionHarness || len(f.Options) != 3 {
		t.Fatalf("field = %+v", f)
	}
	s, err := Unmarshal(Defaults())
	if err != nil || s.Harness.Mode != "on" {
		t.Fatalf("Settings.Harness = %+v, %v", s.Harness, err)
	}
	if _, err := ParseJSON(f, `"sideways"`); err == nil {
		t.Fatal("an unknown mode passed")
	}
}

// TestHarnessMode reads the switch without orchd: on with no store or row,
// then what orch.db holds.
func TestHarnessMode(t *testing.T) {
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	t.Setenv("ORCH_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	if mode, err := HarnessMode(); err != nil || mode != "on" {
		t.Fatalf("with no store: %q, %v", mode, err)
	}
	conn, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if mode, err := HarnessMode(); err != nil || mode != "on" {
		t.Fatalf("with an empty store: %q, %v", mode, err)
	}
	if err := ApplyStore(context.Background(), conn, map[string]any{KeyHarnessMode: "off"}, false, "test"); err == nil {
		t.Fatal("the switch changed without confirmation")
	}
	for _, mode := range []string{"record_only", "off"} {
		if err := ApplyStore(context.Background(), conn, map[string]any{KeyHarnessMode: mode}, true, "test"); err != nil {
			t.Fatal(err)
		}
		if got, err := HarnessMode(); err != nil || got != mode {
			t.Fatalf("after %s: %q, %v", mode, got, err)
		}
	}
	// A row that no longer parses is an error, never a mode.
	if _, err := conn.Exec(`UPDATE config_values SET value = 'not json' WHERE key = ?`, KeyHarnessMode); err != nil {
		t.Fatal(err)
	}
	if mode, err := HarnessModeIn(context.Background(), conn); err == nil {
		t.Fatalf("broken row read as %q", mode)
	}
}

// TestImportLegacyNeverSetsHarnessMode: a config.yaml naming the switch is
// not imported, since only the operator changes it through orchd.
func TestImportLegacyNeverSetsHarnessMode(t *testing.T) {
	conn := openStore(t)
	rep, err := ImportLegacy(context.Background(), conn, writeLegacy(t, "harness:\n  mode: off\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Invalid) != 1 || rep.Invalid[0] != KeyHarnessMode {
		t.Fatalf("report = %+v", rep)
	}
	if mode, err := HarnessModeIn(context.Background(), conn); err != nil || mode != "on" {
		t.Fatalf("mode after import = %q, %v", mode, err)
	}
}

// TestHarnessInstructions: ignore by default, a sensitive enum, and never
// taken from a legacy config.yaml.
func TestHarnessInstructions(t *testing.T) {
	f, ok := FieldFor(KeyHarnessInstructions)
	if !ok || f.Type != TypeEnum || !f.Sensitive || !f.Live || f.Section != SectionHarness {
		t.Fatalf("field = %+v, %v", f, ok)
	}
	s, err := Unmarshal(Defaults())
	if err != nil || s.Harness.DisabledInstructions != "ignore" {
		t.Fatalf("Settings.Harness = %+v, %v", s.Harness, err)
	}
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	t.Setenv("ORCH_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	if how, err := HarnessInstructions(); err != nil || how != "ignore" {
		t.Fatalf("with no store: %q, %v", how, err)
	}
	conn, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := ApplyStore(context.Background(), conn, map[string]any{KeyHarnessInstructions: "remove"}, true, "test"); err != nil {
		t.Fatal(err)
	}
	if how, err := HarnessInstructions(); err != nil || how != "remove" {
		t.Fatalf("after remove: %q, %v", how, err)
	}
	fresh := openStore(t)
	rep, err := ImportLegacy(context.Background(), fresh, writeLegacy(t, "harness:\n  disabled_instructions: remove\n"))
	if err != nil || len(rep.Invalid) != 1 || rep.Invalid[0] != KeyHarnessInstructions {
		t.Fatalf("legacy import = %+v, %v", rep, err)
	}
}
