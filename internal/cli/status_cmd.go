package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/willesq/orchestrator/internal/check"
	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/db"
	"github.com/willesq/orchestrator/internal/harnessmode"
	"github.com/willesq/orchestrator/internal/install"
	"github.com/willesq/orchestrator/internal/paths"
	"github.com/willesq/orchestrator/internal/qdrant"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
	"github.com/willesq/orchestrator/internal/safetynet"
	"github.com/willesq/orchestrator/internal/status"
)

// newStatusCmd builds `orch status`: the full sitrep across every component.
// It deliberately never exits non-zero — `orch check` owns the pass/fail gate —
// and it stays useful with orchd down, which is when it is usually run.
func newStatusCmd(cf clientFactory) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Full status report for every component of the orchestrator",
		Long: `Report the live state of every component: the orchd service, each
supervised subsystem (qdrant engine, workflow worker, sources and docs schedulers,
PR babysitter), the vector store, the on-disk stores and their freshness, harness
	wiring, repository instructions, and the daemon-independent preconditions.

Exits zero even when components are down; use 'orch check' for a pass/fail gate.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			s, err := settings()
			if err != nil {
				return err
			}
			report := status.Collect(c.Context(), statusDeps(cf, s))
			if asJSON {
				return report.RenderJSON(c.OutOrStdout())
			}
			report.Render(c.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the report as JSON")
	return cmd
}

// settings loads the resolved configuration.
func settings() (config.Settings, error) {
	v, err := config.Load()
	if err != nil {
		return config.Settings{}, err
	}
	return config.Unmarshal(v)
}

// statusDeps wires the real collectors the status report reads the world through.
func statusDeps(cf clientFactory, s config.Settings) status.Deps {
	return status.Deps{
		Settings: s,
		Orchd: func(ctx context.Context) (*orchdv1.StatusResponse, error) {
			client, cleanup, err := cf()
			if err != nil {
				return nil, err
			}
			defer cleanup()
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			return client.Status(ctx, &orchdv1.StatusRequest{})
		},
		QdrantReady: func(ctx context.Context) bool { return qdrantReady(ctx, s.QdrantURL()) },
		QdrantKeyRejected: func(ctx context.Context) bool {
			return qdrantKeyRejected(ctx, s.QdrantURL(), qdrantAPIKey(s))
		},
		Service:                serviceInfo,
		Checks:                 check.Preconditions(),
		Store:                  db.OpenReader,
		Harness:                harnessInfo,
		SafetyNet:              safetyNetLines,
		RepositoryInstructions: repositoryInstructions,
		InstructionLoad:        instructionLoad,
		HarnessMode:            harnessmode.Load,
		HarnessRemovesImports:  func() bool { return install.LoadInstructionsState().RemoveImports },
		SpaceLogins: func(ctx context.Context) ([]*orchdv1.SpaceLogin, error) {
			client, cleanup, err := cf()
			if err != nil {
				return nil, err
			}
			defer cleanup()
			// Reason: the first check of each login runs gh and claude,
			// which can take a few seconds.
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			r, err := client.ListSpaces(ctx, &orchdv1.ListSpacesRequest{})
			return r.GetLogins(), err
		},
	}
}

// qdrantReady probes the engine's readiness endpoint at whatever URL is in play,
// which (unlike the provisioner's localhost probe) also covers external engines.
// Redirects are not followed: a readiness check should answer for the host we
// configured, not for wherever it points us.
func qdrantReady(ctx context.Context, baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.JoinPath("readyz").String(), nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

// qdrantKeyRejected reports whether the engine at baseURL refuses key. With no
// key it reports false: an empty key draws a 401 from any keyed engine, which
// says nothing about the key orchd actually sends.
func qdrantKeyRejected(ctx context.Context, baseURL, key string) bool {
	if key == "" {
		return false
	}
	return errors.Is(qdrant.CheckKey(ctx, baseURL, key), qdrant.ErrKeyRejected)
}

// qdrantAPIKey is the key orchd sends to qdrant, resolved like orchd's
// resolveQdrantAPIKey: the env override, else the persisted key file. Unlike
// orchd it never generates a key, so a status check leaves no file behind; a
// missing or whitespace-only file (which orchd would replace) yields "".
func qdrantAPIKey(s config.Settings) string {
	envName := s.RAG.Qdrant.APIKeyEnv
	if envName == "" {
		envName = "QDRANT_API_KEY"
	}
	if k := os.Getenv(envName); k != "" {
		return k
	}
	b, err := os.ReadFile(filepath.Join(paths.DataDir(), "qdrant-api-key"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// serviceInfo describes how orchd is managed: Homebrew's services when installed
// that way, else the launchd agent plist `orch install` writes.
func serviceInfo() status.ServiceInfo {
	if daemonIsHomebrew() {
		return status.ServiceInfo{Manager: "brew services", Detail: "orch formula", Installed: true}
	}
	plist := orchdPlistPath()
	if _, err := os.Stat(plist); err != nil {
		return status.ServiceInfo{Manager: "launchd", Detail: "plist absent: " + plist}
	}
	return status.ServiceInfo{Manager: "launchd", Detail: plist, Installed: true}
}

// harnessInfo reports, per coding-agent harness, how many install edits are still
// pending — including shared instructions, native entry files, hooks and MCP.
func harnessInfo() []status.HarnessInfo {
	home, err := os.UserHomeDir()
	if err != nil {
		return []status.HarnessInfo{{Name: "all", Err: err.Error()}}
	}
	bins, err := installBins("")
	if err != nil {
		return []status.HarnessInfo{{Name: "all", Err: err.Error()}}
	}
	out := make([]status.HarnessInfo, 0, len(install.AllAdapters()))
	for _, a := range install.AllAdapters() {
		info := status.HarnessInfo{Name: a.Name()}
		n, err := install.BuildPlan(a, bins, home).Pending()
		if err != nil {
			info.Err = err.Error()
		} else {
			info.Pending = n
		}
		// Reason: with memory spaces off no tool hook is wanted, so there
		// is nothing to report, as before spaces.
		if !install.SpacesOff() {
			if th, err := install.ToolHooks(a.Name(), bins, home); err != nil {
				info.ToolHooks = &status.ToolHooks{Covered: th.Covered, Err: err.Error()}
			} else {
				info.ToolHooks = &status.ToolHooks{Covered: th.Covered, Wired: th.Wired, Missing: th.Missing}
			}
		}
		if a.Name() == install.ProviderClaudeCode {
			// An unreadable store already fails Pending above.
			info.Disabled, _ = install.DisabledCount()
			info.SecurityOff, _ = install.SensitiveModulesOff()
		}
		out = append(out, info)
	}
	return out
}

// safetyNetLines reports cc-safety-net and the guard rules, read from their
// files so it works with orchd down. Anything but ok is a warning.
func safetyNetLines() []status.Line {
	home, err := os.UserHomeDir()
	if err != nil {
		return []status.Line{{Name: "safety-net", Value: "unknown", Level: status.LevelWarn, Detail: err.Error()}}
	}
	return []status.Line{safetyNetLine(safetynet.Detect(safetynet.Locate(home)))}
}

func safetyNetLine(st safetynet.State) status.Line {
	value, detail := st.Summary()
	l := status.Line{Name: "safety-net", Value: value, Detail: detail, Level: status.LevelOK}
	if !st.OK() {
		l.Level = status.LevelWarn
	}
	return l
}

// installBins resolves the binary paths install plans point at: the given dir, or
// the directory of the running executable.
func installBins(binDir string) (install.Bins, error) {
	if binDir == "" {
		exe, err := os.Executable()
		if err != nil {
			return install.Bins{}, fmt.Errorf("resolve executable: %w", err)
		}
		binDir = filepath.Dir(exe)
	}
	return install.Bins{
		Orch:     filepath.Join(binDir, "orch"),
		OrchHook: filepath.Join(binDir, "orch-hook"),
		Orchd:    filepath.Join(binDir, "orchd"),
	}, nil
}
