package mcpserver

import (
	"context"
	"os"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/willesq/orchestrator/internal/harnessmode"
)

// TestMain keeps every test off this machine's harness integration switch.
func TestMain(m *testing.M) {
	harnessMode = func() harnessmode.Mode { return harnessmode.On }
	os.Exit(m.Run())
}

// withHarnessMode makes the servers read harness integration as mode.
func withHarnessMode(t *testing.T, mode harnessmode.Mode) {
	t.Helper()
	old := harnessMode
	harnessMode = func() harnessmode.Mode { return mode }
	t.Cleanup(func() { harnessMode = old })
}

// TestGated: reads return nothing while disabled; ingest and dispatch still
// run in record_only and return a notice when fully off.
func TestGated(t *testing.T) {
	cases := []struct {
		mode harnessmode.Mode
		kind toolKind
		want string // "ran" when the tool ran
	}{
		{harnessmode.On, toolRead, "ran"},
		{harnessmode.On, toolIngest, "ran"},
		{harnessmode.On, toolDispatch, "ran"},
		{harnessmode.RecordOnly, toolRead, disabledNotice},
		{harnessmode.RecordOnly, toolIngest, "ran"},
		{harnessmode.RecordOnly, toolDispatch, "ran"},
		{harnessmode.Off, toolRead, disabledNotice},
		{harnessmode.Off, toolIngest, offIngestNotice},
		{harnessmode.Off, toolDispatch, offDispatchNotice},
	}
	for _, tc := range cases {
		withHarnessMode(t, tc.mode)
		ran := false
		h := gated(tc.kind, func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ran = true
			return mcp.NewToolResultText("ran"), nil
		})
		r, err := h(context.Background(), mcp.CallToolRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got := resultText(r); got != tc.want || ran != (tc.want == "ran") {
			t.Errorf("%s kind %d: %q (ran %v), want %q", tc.mode, tc.kind, got, ran, tc.want)
		}
	}
}

// TestServersStillOfferEveryTool: disabled, the tool lists do not change,
// so no harness configuration does.
func TestServersStillOfferEveryTool(t *testing.T) {
	withHarnessMode(t, harnessmode.Off)
	if n := len(NewRAG(nil).ListTools()); n != 4 {
		t.Fatalf("RAG tools = %d", n)
	}
	if n := len(NewQueue(nil).ListTools()); n != 4 {
		t.Fatalf("queue tools = %d", n)
	}
}
