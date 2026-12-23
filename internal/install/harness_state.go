package install

import (
	"io/fs"
	"path"
	"path/filepath"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/harnessmode"
)

// While harness integration is disabled (harness.mode record_only or off),
// orch's instruction files load nothing: the shared policy, every module and
// every on-demand policy file hold only DisabledFileBody. Every import that
// points at them, in the managed block or anywhere else, then brings in
// nothing. With harness.disabled_instructions "remove" the managed block is
// emptied as well, its markers kept so turning integration back on restores
// it. install and the instructions provider render the same state, so
// neither undoes the other and orch status reports no drift.

// DisabledFileBody is what each orch instruction file holds while harness
// integration is disabled. Reason: an empty file reads as "not present" to
// uninstall and drift checks, so it would be left behind; a comment is
// nothing an agent acts on.
const DisabledFileBody = "<!-- orch harness integration is disabled: nothing loads from this file until it is turned back on -->\n"

// InstructionsState is what harness integration asks of orch's instruction
// files.
type InstructionsState struct {
	// Disabled makes every orch instruction file hold DisabledFileBody.
	Disabled bool
	// RemoveImports also empties each entry file's managed block.
	RemoveImports bool
}

// OwnedBody is shipped, or DisabledFileBody while disabled.
func (s InstructionsState) OwnedBody(shipped []byte) []byte {
	if s.Disabled {
		return []byte(DisabledFileBody)
	}
	return shipped
}

// loadInstructionsState reads the switch; tests replace it.
var loadInstructionsState = readInstructionsState

// readInstructionsState reads the switch from this machine's orch. A store
// that cannot be read is on (harnessmode.Load) and ignore, so instructions
// load as usual.
func readInstructionsState() InstructionsState {
	mode := harnessmode.Load()
	if !mode.Quiet() {
		return InstructionsState{}
	}
	how, err := config.HarnessInstructions()
	if err != nil {
		how = ""
	}
	return StateOf(mode, how)
}

// StateOf is what mode and harness.disabled_instructions (how) ask of the
// instruction files; an unknown how is ignore.
func StateOf(mode harnessmode.Mode, how string) InstructionsState {
	if !mode.Quiet() {
		return InstructionsState{}
	}
	return InstructionsState{Disabled: true, RemoveImports: how == "remove"}
}

// LoadInstructionsState is what harness integration asks of orch's
// instruction files on this machine.
func LoadInstructionsState() InstructionsState { return loadInstructionsState() }

// SetInstructionsStateLoader replaces how install reads the switch; tests
// use it.
func SetInstructionsStateLoader(f func() InstructionsState) (restore func()) {
	prev := loadInstructionsState
	loadInstructionsState = f
	return func() { loadInstructionsState = prev }
}

// OwnedFile is one instruction file orch owns outright, with what this build
// ships for it.
type OwnedFile struct {
	Path string
	Body []byte
}

// PolicyFiles are the shared policy and every on-demand policy file, the
// owned instruction files besides the modules.
func PolicyFiles(home string) []OwnedFile {
	out := []OwnedFile{{Path: SharedPolicyPath(home), Body: []byte(memoryInstructions)}}
	names, _ := fs.Glob(policyFiles, "policy/*.md")
	for _, src := range names {
		body, _ := policyFiles.ReadFile(src)
		out = append(out, OwnedFile{Path: filepath.Join(policyDir(home), path.Base(src)), Body: body})
	}
	return out
}
