package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/harnessmode"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
)

// `orch harness [on|off]`: the harness integration switch (harness.mode).
// orchd changes it only for the operator, confirmed and on its own.

func newHarnessCmd(cf clientFactory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "harness",
		Short: "Show or switch harness integration (on, record-only, off)",
		Long: config.HarnessModeHelp + `

With no subcommand, prints the current mode, read from this machine's orch
without asking orchd.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			printHarnessMode(c.OutOrStdout(), harnessmode.Load())
			return nil
		},
	}
	cmd.AddCommand(newHarnessOnCmd(cf), newHarnessOffCmd(cf))
	return cmd
}

func newHarnessOnCmd(cf clientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "on",
		Short: "Turn harness integration back on (operator only)",
		Long: `Turns harness integration back on: hooks and orch's MCP tools return memory,
digests and tasks to sessions again. Sessions already running get them from
their next hook.

Refused inside an agent session (Claude Code, Codex) and inside tasks orchd
runs; while a spaces policy is applied, only Orch.app may change it.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return withClient(cf, func(ctx context.Context, client orchdv1.OrchdClient) error {
				if err := setHarnessMode(ctx, client, harnessmode.On); err != nil {
					return err
				}
				printHarnessMode(c.OutOrStdout(), harnessmode.On)
				return nil
			})
		},
	}
}

func newHarnessOffCmd(cf clientFactory) *cobra.Command {
	var noRecord, confirm bool
	var instructions string
	cmd := &cobra.Command{
		Use:   "off --confirm [--no-record] [--instructions ignore|remove]",
		Short: "Disable harness integration: sessions get nothing back from orch (operator only)",
		Long: `Disables harness integration. Every harness stays wired, but hooks print
nothing, orch's instruction files load nothing and orch's MCP tools return no
memory or tasks.

--instructions ignore (the stored choice when not given; ignore by default)
keeps every import in CLAUDE.md, GEMINI.md and Codex's AGENTS.md while orch's
files load nothing; remove also takes the imports out of orch's managed block.
Turning integration back on restores both. New sessions pick it up.

By default sessions are still recorded into memory (record-only). With
--no-record nothing is recorded either: no session records or summaries, no
session pins or command log, and new tasks are refused. --no-record is refused
while a spaces policy is applied.

Running or waiting tasks are listed first: disabling interrupts their work,
and waiting tasks still start.

Refused inside an agent session (Claude Code, Codex) and inside tasks orchd
runs; while a spaces policy is applied, only Orch.app may change it.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			mode := harnessmode.RecordOnly
			if noRecord {
				mode = harnessmode.Off
			}
			if instructions != "" && instructions != "ignore" && instructions != "remove" {
				return fmt.Errorf("--instructions is ignore or remove, not %q", instructions)
			}
			out := c.OutOrStdout()
			return withClient(cf, func(ctx context.Context, client orchdv1.OrchdClient) error {
				tasks, err := headlessTasks(ctx, client)
				if err != nil {
					fmt.Fprintf(out, "could not list running tasks: %v\n", err)
				}
				warnHeadlessTasks(out, tasks, mode)
				if !confirm {
					return errors.New("disabling harness integration changes what every session gets from orch; add --confirm to proceed")
				}
				// Reason: set first, so the instruction files go straight to
				// the chosen state rather than through the old one.
				if instructions != "" {
					if _, err := client.SetConfig(ctx, &orchdv1.SetConfigRequest{
						Values: map[string]string{config.KeyHarnessInstructions: strconv.Quote(instructions)}, ConfirmSensitive: true,
					}); err != nil {
						return err
					}
				}
				if err := setHarnessMode(ctx, client, mode); err != nil {
					return err
				}
				printHarnessMode(out, mode)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&instructions, "instructions", "", "ignore (orch's instruction files load nothing) or remove (also take the imports out of orch's managed block)")
	cmd.Flags().BoolVar(&noRecord, "no-record", false, "record nothing either (fully off); refused while a spaces policy is applied")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm disabling harness integration")
	return cmd
}

// setHarnessMode asks orchd to switch harness integration to mode.
func setHarnessMode(ctx context.Context, client orchdv1.OrchdClient, mode harnessmode.Mode) error {
	_, err := client.SetConfig(ctx, &orchdv1.SetConfigRequest{
		Values: map[string]string{config.KeyHarnessMode: strconv.Quote(string(mode))}, ConfirmSensitive: true,
	})
	return err
}

// headlessTasks lists the tasks running or waiting to run.
func headlessTasks(ctx context.Context, client orchdv1.OrchdClient) ([]*orchdv1.Task, error) {
	var tasks []*orchdv1.Task
	for _, st := range []string{"in_progress", "pending"} {
		resp, err := client.ListTasks(ctx, &orchdv1.ListTasksRequest{Status: st})
		if err != nil {
			return tasks, err
		}
		tasks = append(tasks, resp.GetTasks()...)
	}
	return tasks, nil
}

// warnHeadlessTasks says what disabling into mode does to tasks.
func warnHeadlessTasks(out io.Writer, tasks []*orchdv1.Task, mode harnessmode.Mode) {
	if len(tasks) == 0 {
		return
	}
	fmt.Fprintf(out, "warning: %d headless task(s) are running or waiting; disabling now will interrupt their work:\n", len(tasks))
	for _, t := range tasks {
		fmt.Fprintf(out, "  %s  %s  %s  (since %s)\n", t.GetId(), t.GetAgent(), t.GetStatus(), orUnknown(t.GetUpdatedAt()))
	}
	if mode == harnessmode.Off {
		fmt.Fprintln(out, "  they keep running, but orch stops tracking them: their pins, session records and summaries are lost, so completion and verification may not land; waiting tasks still start")
		return
	}
	fmt.Fprintln(out, "  they keep running but stop receiving memory and updates from orch; their sessions are still recorded; waiting tasks still start")
}

// printHarnessMode says what mode means for sessions.
func printHarnessMode(out io.Writer, mode harnessmode.Mode) {
	switch mode {
	case harnessmode.RecordOnly:
		fmt.Fprintln(out, "harness integration: disabled, recording — sessions get nothing back from orch but are still recorded into memory")
	case harnessmode.Off:
		fmt.Fprintln(out, "harness integration: fully disabled — sessions get nothing back from orch, nothing is recorded and new tasks are refused")
	default:
		fmt.Fprintln(out, "harness integration: on")
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
