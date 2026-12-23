package status

import (
	"strings"
	"testing"

	"github.com/willesq/orchestrator/internal/harnessmode"
)

// TestHarnessModeLine: the harness wiring section names a disabled
// integration first, and says nothing while it is on.
func TestHarnessModeLine(t *testing.T) {
	cases := []struct {
		mode      harnessmode.Mode
		wantValue string
		wantHas   string
	}{
		{harnessmode.On, "", ""},
		{harnessmode.RecordOnly, "disabled, recording", "still recorded into memory"},
		{harnessmode.Off, "fully disabled", "nothing is recorded"},
	}
	for _, tc := range cases {
		mode := tc.mode
		sec := harnessSection(Deps{
			Harness:     func() []HarnessInfo { return []HarnessInfo{{Name: "claude-code"}} },
			HarnessMode: func() harnessmode.Mode { return mode },
		})
		first := sec.Lines[0]
		if tc.wantValue == "" {
			if first.Name != "claude-code" || len(sec.Lines) != 1 {
				t.Errorf("%s: lines = %+v", mode, sec.Lines)
			}
			continue
		}
		if first.Name != "integration" || first.Value != tc.wantValue || first.Level != LevelWarn ||
			!strings.Contains(first.Detail, tc.wantHas) || !strings.Contains(first.Detail, "orch harness on") {
			t.Errorf("%s: first line = %+v", mode, first)
		}
	}
	// With nothing else to inspect, a disabled integration is still shown.
	sec := harnessSection(Deps{
		Harness:     func() []HarnessInfo { return nil },
		HarnessMode: func() harnessmode.Mode { return harnessmode.Off },
	})
	if sec.Note != "" || len(sec.Lines) != 1 || !strings.Contains(sec.Lines[0].Detail, "load nothing") {
		t.Fatalf("section = %+v", sec)
	}
	sec = harnessSection(Deps{
		Harness:               func() []HarnessInfo { return nil },
		HarnessMode:           func() harnessmode.Mode { return harnessmode.RecordOnly },
		HarnessRemovesImports: func() bool { return true },
	})
	if !strings.Contains(sec.Lines[0].Detail, "imports are out") {
		t.Fatalf("remove not named: %+v", sec.Lines[0])
	}
}
