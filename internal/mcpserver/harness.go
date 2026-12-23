package mcpserver

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/willesq/orchestrator/internal/harnessmode"
)

// Harness integration (harness.mode). Disabled, the servers keep offering
// every tool, so no harness configuration changes, but a session gets no
// memory or tasks back. record_only still stores what a session ingests and
// still dispatches; off stores and dispatches nothing.

// harnessMode reports the switch's mode, read on every call so a change
// applies to running sessions; tests replace it.
var harnessMode = harnessmode.Load

// toolKind says how a tool behaves while harness integration is disabled.
type toolKind int

const (
	// toolRead returns memory, tasks or routing, or changes memory other
	// than by recording into it (deleting a source): nothing while disabled.
	toolRead toolKind = iota
	// toolIngest records into memory: kept in record_only.
	toolIngest
	// toolDispatch starts a task: kept in record_only, which still records
	// task sessions.
	toolDispatch
)

// The results a disabled server returns instead of running a tool.
const (
	disabledNotice    = "orch integration is disabled; no memory or tasks are returned"
	offIngestNotice   = "orch integration is fully disabled; nothing was stored"
	offDispatchNotice = "orch integration is fully disabled; no task was dispatched"
)

// gated runs h only when harness integration allows a tool of kind.
func gated(kind toolKind, h server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mode := harnessMode()
		switch {
		case !mode.Quiet():
			return h(ctx, req)
		case kind == toolIngest && mode.Records(), kind == toolDispatch && mode.Records():
			return h(ctx, req)
		case kind == toolIngest:
			return mcp.NewToolResultText(offIngestNotice), nil
		case kind == toolDispatch:
			return mcp.NewToolResultText(offDispatchNotice), nil
		}
		return mcp.NewToolResultText(disabledNotice), nil
	}
}
