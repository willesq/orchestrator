package install

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/db"
	"github.com/willesq/orchestrator/internal/harnessmode"
)

// TestReadInstructionsState follows the stored switch: on loads as usual,
// either disabled mode disables, and remove applies only while disabled.
func TestReadInstructionsState(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	t.Setenv("ORCH_DATA_DIR", data)
	t.Setenv("ORCH_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	if st := readInstructionsState(); st != (InstructionsState{}) {
		t.Fatalf("with no store: %+v", st)
	}
	conn, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	set := func(values map[string]any) {
		t.Helper()
		if err := config.ApplyStore(context.Background(), conn, values, true, "test"); err != nil {
			t.Fatal(err)
		}
	}
	set(map[string]any{config.KeyHarnessInstructions: "remove"})
	if st := readInstructionsState(); st != (InstructionsState{}) {
		t.Fatalf("remove while on: %+v", st)
	}
	for _, mode := range []string{"record_only", "off"} {
		set(map[string]any{config.KeyHarnessMode: mode})
		if err := harnessmode.Write(data, harnessmode.Mode(mode)); err != nil {
			t.Fatal(err)
		}
		if st := readInstructionsState(); st != (InstructionsState{Disabled: true, RemoveImports: true}) {
			t.Fatalf("%s with remove: %+v", mode, st)
		}
	}
	set(map[string]any{config.KeyHarnessInstructions: "ignore"})
	if st := readInstructionsState(); st != (InstructionsState{Disabled: true}) {
		t.Fatalf("off with ignore: %+v", st)
	}
	if got := LoadInstructionsState(); got != (InstructionsState{}) {
		t.Fatalf("LoadInstructionsState ignored the test loader: %+v", got)
	}
}

// TestOwnedBodyAndPolicyFiles: disabled, an owned file holds the comment;
// the owned policy files are the shared policy and every on-demand file.
func TestOwnedBodyAndPolicyFiles(t *testing.T) {
	if got := (InstructionsState{}).OwnedBody([]byte("x")); string(got) != "x" {
		t.Fatalf("on = %q", got)
	}
	if got := (InstructionsState{Disabled: true}).OwnedBody([]byte("x")); string(got) != DisabledFileBody {
		t.Fatalf("disabled = %q", got)
	}
	home := t.TempDir()
	files := PolicyFiles(home)
	if files[0].Path != SharedPolicyPath(home) || string(files[0].Body) != memoryInstructions || len(files) < 2 {
		t.Fatalf("policy files = %+v", files)
	}
	for _, f := range files[1:] {
		if filepath.Dir(f.Path) != policyDir(home) || len(f.Body) == 0 {
			t.Fatalf("on-demand file = %s (%d bytes)", f.Path, len(f.Body))
		}
	}
}

// TestRenderManagedBlockRemovesImports: removing empties the block between
// its markers and keeps every other line.
func TestRenderManagedBlockRemovesImports(t *testing.T) {
	old := []byte("Mine\n" + instructionBegin + "\n@/x\n" + instructionEnd + "\nAfter\n")
	got, err := RenderManagedBlock(old, t.TempDir(), "claude-code", func(Module) bool { return true },
		InstructionsState{Disabled: true, RemoveImports: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Mine\n" + instructionBegin + "\n" + instructionEnd + "\nAfter\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// RemoveImports without Disabled changes nothing.
	got, err = RenderManagedBlock(old, "/h", "claude-code", func(Module) bool { return false }, InstructionsState{RemoveImports: true})
	if err != nil || string(got) == "Mine\n"+instructionBegin+"\n"+instructionEnd+"\nAfter\n" {
		t.Fatalf("remove while on emptied the block: %q, %v", got, err)
	}
}

// TestSetInstructionsStateLoader replaces the reader and puts it back.
func TestSetInstructionsStateLoader(t *testing.T) {
	want := InstructionsState{Disabled: true, RemoveImports: true}
	restore := SetInstructionsStateLoader(func() InstructionsState { return want })
	if got := LoadInstructionsState(); got != want {
		t.Fatalf("replaced loader = %+v", got)
	}
	restore()
	if got := LoadInstructionsState(); got != (InstructionsState{}) {
		t.Fatalf("restored loader = %+v", got)
	}
}

// TestStateOf: only a disabled mode disables, and only "remove" removes.
func TestStateOf(t *testing.T) {
	for _, tc := range []struct {
		mode harnessmode.Mode
		how  string
		want InstructionsState
	}{
		{harnessmode.On, "remove", InstructionsState{}},
		{harnessmode.RecordOnly, "remove", InstructionsState{Disabled: true, RemoveImports: true}},
		{harnessmode.Off, "ignore", InstructionsState{Disabled: true}},
		{harnessmode.Off, "", InstructionsState{Disabled: true}},
	} {
		if got := StateOf(tc.mode, tc.how); got != tc.want {
			t.Errorf("StateOf(%s, %q) = %+v", tc.mode, tc.how, got)
		}
	}
}
