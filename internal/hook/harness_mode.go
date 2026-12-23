package hook

import (
	"io"

	"github.com/willesq/orchestrator/internal/harnessmode"
	"github.com/willesq/orchestrator/internal/spaces"
)

// Harness integration (harness.mode). Disabled, the hooks stay installed but
// print nothing, so a session gets nothing back from orch: no digest, no
// prompt context, no updates, no resume brief and no guard deny. record_only
// still does everything that records the session (records, checkpoints, the
// session-end ingest and summary, subagent events, re-ingesting edited
// documents, the PR sweep, session pins and the command log); off returns
// before reading the payload, recording nothing.

// harnessMode reports the switch's mode; tests replace it.
var harnessMode = harnessmode.Load

// drain reads and discards what the harness sends, up to maxPayload, so a
// harness still writing the payload never sees the pipe close early.
func drain(in io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(in, maxPayload))
}

// dispatchRecordOnly is dispatch for record_only: what records the session
// runs, and nothing reaches the session. Reads made only to show something
// (the memory search, the enforcement notice) are skipped, and so is marking
// events or chunks as shown, so a session after the switch is turned back
// on still gets them.
func dispatchRecordOnly(event string, p Payload, cf clientFactory) error {
	switch event {
	case "session-start":
		if !spacesOff() {
			pinSession(p, cf)
		}
		return nil
	case "user-prompt-submit":
		// Reason: nothing here records; the prompt reaches memory through
		// the transcript at stop and session-end.
		return nil
	case "stop":
		return stop(p)
	case "session-end":
		if !spacesOff() {
			endSession(p, cf)
		}
		return sessionEnd(p, cf)
	case "pre-compact":
		return preCompact(p)
	case "subagent-stop":
		return subagentStop(p)
	case "post-tool-use":
		return postToolUse(p)
	case "pre-tool-use", "cwd-changed":
		if !spacesOff() {
			recordToolEventOnly(event, p, cf)
		}
		return nil
	default:
		return nil
	}
}

// recordToolEventOnly decides a tool event as the guard and the terms check
// would, then logs it as not enforced: the command log keeps what would
// have been refused, but nothing is refused, printed or put on the spaces
// stream as a refusal.
func recordToolEventOnly(event string, p Payload, cf clientFactory) {
	res := decideWithin(guardTimeout, guardInput(event, p))
	if event == "pre-tool-use" && res.Verdict != spaces.Refuse {
		if t := outboundTerms(p, res.Terms); t.Refuse {
			res = termsRefusal(res, t)
		}
	}
	res.Verdict, res.Enforced = spaces.Allow, false
	recordToolEvent(event, p, cf, &res)
}
