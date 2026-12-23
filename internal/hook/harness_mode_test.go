package hook

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/willesq/orchestrator/internal/events"
	"github.com/willesq/orchestrator/internal/handoff"
	"github.com/willesq/orchestrator/internal/harnessmode"
	"github.com/willesq/orchestrator/internal/paths"
	"github.com/willesq/orchestrator/internal/spaces"
)

// withHarnessMode makes the hooks read harness integration as mode.
func withHarnessMode(t *testing.T, mode harnessmode.Mode) {
	t.Helper()
	old := harnessMode
	harnessMode = func() harnessmode.Mode { return mode }
	t.Cleanup(func() { harnessMode = old })
}

// allEvents are every event slug the install registers.
var allEvents = []string{"session-start", "user-prompt-submit", "stop", "session-end", "pre-compact",
	"subagent-stop", "post-tool-use", "pre-tool-use", "cwd-changed"}

// payloadJSON is a payload every handler would act on.
func payloadJSON(transcript string) string {
	return `{"session_id":"sid","cwd":"/scratch/project","transcript_path":"` + transcript + `",` +
		`"prompt":"what did we decide about the socket test?","parent_session_id":"parent","subagent_type":"dev",` +
		`"final_response":"done","old_cwd":"/scratch/project","new_cwd":"/scratch/outside",` +
		`"tool_name":"Bash","tool_input":{"command":"cat /scratch/outside/x"}}`
}

// TestHarnessOffReturnsAtOnce: fully off, every hook drains its payload and
// returns, printing, writing and asking orchd nothing.
func TestHarnessOffReturnsAtOnce(t *testing.T) {
	guardSetup(t, spaces.SwitchStrict, "/scratch/project", "/scratch/outside")
	withSpacesOff(t, false)
	withHarnessMode(t, harnessmode.Off)
	transcript := writeSampleTranscript(t)
	before := dirEntries(t, paths.DataDir())
	c := &offClient{fakeClient: &fakeClient{search: hitsResp(0.9)}}
	for _, slug := range allEvents {
		in := strings.NewReader(payloadJSON(transcript))
		var out bytes.Buffer
		if err := run([]string{slug}, in, &out, factory(c, nil)); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Errorf("%s printed %q", slug, out.String())
		}
		if in.Len() != 0 {
			t.Errorf("%s left %d byte(s) of its payload unread", slug, in.Len())
		}
	}
	if c.ingestCalls != 0 || len(c.searchReqs) != 0 || len(c.summarized) != 0 || len(c.pins) != 0 || len(c.ends) != 0 || len(c.events) != 0 {
		t.Fatalf("asked orchd: %d ingest, %d search, %d summary, %d pin, %d end, %d tool event",
			c.ingestCalls, len(c.searchReqs), len(c.summarized), len(c.pins), len(c.ends), len(c.events))
	}
	if after := dirEntries(t, paths.DataDir()); after != before {
		t.Fatalf("wrote into the data directory:\nbefore %s\nafter  %s", before, after)
	}
}

// TestHarnessRecordOnlyRecords: record_only prints nothing, yet every hook
// that records the session still does.
func TestHarnessRecordOnlyRecords(t *testing.T) {
	guardSetup(t, spaces.SwitchStrict, "/scratch/project", "/scratch/outside")
	setEnforcementFake(t, relaxedState(), nil)
	refused := 0
	old := appendRefusal
	appendRefusal = func(events.Event) error { refused++; return nil }
	t.Cleanup(func() { appendRefusal = old })
	withSpacesOff(t, false)
	withHarnessMode(t, harnessmode.RecordOnly)
	_ = events.Append(paths.EventsDir(), "sid", events.Event{Kind: "complete", Source: "dev", Summary: "shipped"})
	transcript := writeSampleTranscript(t)
	c := &offClient{fakeClient: &fakeClient{search: hitsResp(0.9)}}
	for _, slug := range allEvents {
		var out bytes.Buffer
		if err := run([]string{slug}, strings.NewReader(payloadJSON(transcript)), &out, factory(c, nil)); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Errorf("%s printed %q", slug, out.String())
		}
	}
	// Shown nothing, asked nothing to show.
	if len(c.searchReqs) != 0 || enforcementFake.calls != 0 {
		t.Fatalf("searched %d time(s), read the switches %d time(s)", len(c.searchReqs), enforcementFake.calls)
	}
	if path, _ := statePath("sid"); fileExists(path) {
		t.Fatal("marked events or chunks as shown")
	}
	// Recorded: pin, record, ingest and summary, end, subagent event, command log.
	if len(c.pins) != 1 || len(c.ends) != 1 {
		t.Fatalf("pinned %d, ended %d", len(c.pins), len(c.ends))
	}
	if !fileExists(filepath.Join(paths.SessionsDir(), "sid.yaml")) {
		t.Fatal("no session record")
	}
	if c.ingestCalls != 1 || len(c.summarized) != 1 {
		t.Fatalf("ingested %d, summarized %d", c.ingestCalls, len(c.summarized))
	}
	if evs, _ := events.Read(paths.EventsDir(), "parent"); len(evs) != 1 {
		t.Fatalf("subagent events = %v", evs)
	}
	if len(c.events) != 2 {
		t.Fatalf("command log got %d event(s), want pre-tool-use and cwd-changed", len(c.events))
	}
	for _, e := range c.events {
		if e.GetGuardEnforced() {
			t.Errorf("%s logged as enforced", e.GetEvent())
		}
	}
	if pre := c.events[0]; pre.GetGuardVerdict() != string(spaces.Refuse) {
		t.Errorf("pre-tool-use logged verdict %q, want the refusal it would have given", pre.GetGuardVerdict())
	}
	if refused != 0 {
		t.Fatalf("reported %d refusal(s)", refused)
	}
	pending, _ := handoff.Sessions(handoff.Dir(), timeAhead())
	if len(pending) != 1 || pending[0].ID != "sid" {
		t.Fatalf("transcript handed off: %+v", pending)
	}
}

// TestHarnessRecordOnlySpacesOff: with spaces off, record_only pins nothing
// and logs no tool calls, as on.
func TestHarnessRecordOnlySpacesOff(t *testing.T) {
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	withSpacesOff(t, true)
	withHarnessMode(t, harnessmode.RecordOnly)
	c := &offClient{fakeClient: &fakeClient{}}
	for _, slug := range []string{"session-start", "pre-tool-use", "cwd-changed", "session-end", "unknown-event"} {
		if err := run([]string{slug}, strings.NewReader(payloadJSON("")), &bytes.Buffer{}, factory(c, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.pins) != 0 || len(c.ends) != 0 || len(c.events) != 0 {
		t.Fatalf("pinned %d, ended %d, logged %d", len(c.pins), len(c.ends), len(c.events))
	}
}

// TestHarnessOnUnchanged: on, the hooks still return what they did.
func TestHarnessOnUnchanged(t *testing.T) {
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	withSpacesOff(t, true)
	withHarnessMode(t, harnessmode.On)
	_ = events.Append(paths.EventsDir(), "sid", events.Event{Kind: "complete", Source: "dev", Summary: "shipped"})
	var out bytes.Buffer
	if err := run([]string{"session-start"}, strings.NewReader(`{"session_id":"sid"}`), &out, factory(&fakeClient{}, nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "shipped") {
		t.Fatalf("session-start printed %q", out.String())
	}
}

// dirEntries lists every path under dir, for comparing before and after.
func dirEntries(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(dir, func(path string, _ os.FileInfo, err error) error {
		if err == nil {
			b.WriteString(path + "\n")
		}
		return nil
	})
	return b.String()
}

func timeAhead() time.Time { return time.Now().Add(time.Minute) }
