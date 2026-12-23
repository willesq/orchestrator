package status

import "github.com/willesq/orchestrator/internal/harnessmode"

// harnessModeLine reports harness integration switched off (harness.mode),
// and what that did to the instruction files. On there is nothing to say,
// so the report is as before the switch.
func harnessModeLine(mode harnessmode.Mode, removesImports bool) (Line, bool) {
	files := "orch's instruction files load nothing"
	if removesImports {
		files = "orch's imports are out of the instruction files"
	}
	switch mode {
	case harnessmode.RecordOnly:
		return Line{Name: "integration", Value: "disabled, recording", Level: LevelWarn,
			Detail: "sessions get nothing back from orch but are still recorded into memory; " + files + "; turn on with 'orch harness on' or in Orch.app"}, true
	case harnessmode.Off:
		return Line{Name: "integration", Value: "fully disabled", Level: LevelWarn,
			Detail: "sessions get nothing back from orch, nothing is recorded and new tasks are refused; " + files + "; turn on with 'orch harness on' or in Orch.app"}, true
	}
	return Line{}, false
}
