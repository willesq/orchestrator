// Package instructions is the settings provider for what orch puts in front
// of agents at startup: each instruction module shipped in the binary (on
// when the managed block of each harness entry file imports it, or for Codex
// lists it), and each Claude Code subagent and skill it ships (on when its
// files are installed under ~/.claude).
//
// It is authoritative: the block, the module files and the marked asset
// files are orch's, so orch.db decides what loads on this machine and every
// poll rewrites what drifted. Text outside the managed block is never
// touched, a file of the user's own is never overwritten or removed, and an
// entry file without the block (a harness orch install never wired) is left
// alone.
package instructions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/willesq/orchestrator/internal/install"
	"github.com/willesq/orchestrator/internal/settings"
)

// Provider manages the instruction modules of one home.
type Provider struct {
	home    string
	modules func() ([]install.Module, error)
	assets  func() ([]install.ClaudeAsset, error)
	// state is what harness integration asks of the instruction files,
	// read on every poll so a switch takes effect within one.
	state func() install.InstructionsState
	// notRegular holds the module paths the last Read found to be a
	// symlink or other non-regular file. Enforce leaves them alone: the
	// watcher writes without anyone acting, so following a planted link
	// would let it overwrite any file the user owns.
	notRegular map[string]bool
}

// New returns the provider for a home and the modules this build ships.
func New(home string) *Provider {
	return &Provider{home: home, modules: install.Modules, assets: install.ClaudeAssets, state: install.LoadInstructionsState}
}

// WithState makes the provider read what harness integration asks of the
// instruction files from state, as orchd does from its own store rather
// than opening orch.db on every poll.
func (p *Provider) WithState(state func() install.InstructionsState) *Provider {
	p.state = state
	return p
}

// Payload is what a module is listed with: everything the settings UI shows,
// including the full text an agent reads.
type Payload struct {
	Title       string `json:"title"`
	Group       string `json:"group"`
	Description string `json:"description,omitempty"`
	Body        string `json:"body"`
	Path        string `json:"path"`
	Default     bool   `json:"default"`
	// Sensitive modules carry the agents' security policy; clients confirm
	// before turning one off.
	Sensitive bool `json:"sensitive,omitempty"`
	// Files are every file a subagent or skill installs, the main one first.
	Files []string `json:"files,omitempty"`
}

// Name implements settings.Provider.
func (*Provider) Name() string { return install.InstructionsProvider }

// Title implements settings.Provider.
func (*Provider) Title() string { return "Instructions" }

// Kinds implements settings.Provider. StateInFile: a module is listed whether
// or not it is imported, so it is toggled in place and never "removed".
func (*Provider) Kinds() []settings.KindSpec {
	return []settings.KindSpec{
		{Name: install.KindModule, Title: "Instruction modules", GroupTitle: "Topic", StateInFile: true},
		{Name: install.KindAgent, Title: "Subagents", GroupTitle: "Kind", StateInFile: true},
		{Name: install.KindSkill, Title: "Skills", GroupTitle: "Kind", StateInFile: true},
	}
}

// Read implements settings.Provider: every harness entry file, module file
// and policy file, so Enforce may rewrite any of them.
func (p *Provider) Read() (map[string][]byte, error) {
	mods, err := p.modules()
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, e := range install.InstructionEntries(p.home) {
		b, err := settings.ReadFile(e.Path)
		if err != nil {
			return nil, err
		}
		files[e.Path] = b
	}
	p.notRegular = map[string]bool{}
	owned := make([]string, 0, len(mods))
	for _, m := range mods {
		owned = append(owned, install.ModulePath(p.home, m.Slug))
	}
	for _, f := range install.PolicyFiles(p.home) {
		owned = append(owned, f.Path)
	}
	for _, path := range owned {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			p.notRegular[path] = true
			files[path] = nil
			continue
		}
		b, err := settings.ReadFile(path)
		if err != nil {
			return nil, err
		}
		files[path] = b
	}
	if err := p.readAssets(files); err != nil {
		return nil, err
	}
	return files, nil
}

// Observe implements settings.Provider. Every shipped module is an item with
// its default state; the stored choice, not the file, decides whether it is on.
func (p *Provider) Observe(map[string][]byte) ([]settings.Item, error) {
	mods, err := p.modules()
	if err != nil {
		return nil, err
	}
	out := make([]settings.Item, 0, len(mods))
	for _, m := range mods {
		payload, err := json.Marshal(Payload{Title: m.Title, Group: m.Group, Description: m.Description,
			Body: m.Body, Path: install.ModulePath(p.home, m.Slug), Default: m.Default, Sensitive: m.Sensitive})
		if err != nil {
			return nil, err
		}
		out = append(out, settings.Item{Kind: install.KindModule, Identity: m.Slug, Payload: payload,
			Enabled: m.Default, Origin: settings.OriginOrch})
	}
	assets, err := p.observeAssets()
	if err != nil {
		return nil, err
	}
	return append(out, assets...), nil
}

// Enforce implements settings.Authoritative: each wired entry file's managed
// block loads exactly the enabled modules, and, once any harness is wired,
// each module and policy file matches what this build ships. While harness
// integration is disabled those files hold install.DisabledFileBody, and the
// block is emptied when the imports are to be removed
// (install.InstructionsState). An entry with broken markers, or an owned
// path that is not a regular file, is reported and skipped without holding
// up the rest.
func (p *Provider) Enforce(files map[string][]byte, enabled func(kind, identity string) (bool, bool)) (settings.Changes, error) {
	mods, err := p.modules()
	if err != nil {
		return settings.Changes{}, err
	}
	on := func(m install.Module) bool {
		if v, known := enabled(install.KindModule, m.Slug); known {
			return v
		}
		return m.Default
	}
	st := install.InstructionsState{}
	if p.state != nil {
		st = p.state()
	}
	changed := map[string][]byte{}
	c := settings.Changes{Write: changed}
	var problems []error
	wired, claudeWired := false, false
	for _, e := range install.InstructionEntries(p.home) {
		old := files[e.Path]
		if !install.HasManagedBlock(old) {
			continue
		}
		wired = true
		claudeWired = claudeWired || e.Target == "claude-code"
		next, err := install.RenderManagedBlock(old, p.home, e.Target, on, st)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w — fix the orchestrator-managed markers by hand", e.Path, err))
			continue
		}
		if string(next) != string(old) {
			changed[e.Path] = next
		}
	}
	if !wired {
		// Reason: no harness was wired by orch install, so nothing would load
		// the modules; writing them would only litter an unconfigured home.
		return c, errors.Join(problems...)
	}
	for _, m := range mods {
		p.enforceOwned(install.OwnedFile{Path: install.ModulePath(p.home, m.Slug), Body: []byte(m.Body)}, files, st, changed, &problems)
	}
	for _, f := range install.PolicyFiles(p.home) {
		// Reason: orch install alone repairs the policy files while
		// integration is on, as before the switch, so the watcher never
		// overwrites a hand edit of them; it only puts back what its
		// disabled state replaced.
		if !st.Disabled && string(files[f.Path]) != install.DisabledFileBody {
			continue
		}
		p.enforceOwned(f, files, st, changed, &problems)
	}
	// Reason: only Claude Code loads ~/.claude agents and skills; a home
	// where install never wired it gets none.
	if claudeWired {
		more, err := p.enforceAssets(files, enabled, &c)
		if err != nil {
			return settings.Changes{}, err
		}
		problems = append(problems, more...)
	}
	return c, errors.Join(problems...)
}

// enforceOwned makes one owned file hold what st asks of it, unless it is
// not a regular file, which is reported instead.
func (p *Provider) enforceOwned(f install.OwnedFile, files map[string][]byte, st install.InstructionsState, changed map[string][]byte, problems *[]error) {
	if p.notRegular[f.Path] {
		*problems = append(*problems, fmt.Errorf("%s is not a regular file; orch owns it and will not write through it — remove it and orch restores it", f.Path))
		return
	}
	if want := st.OwnedBody(f.Body); string(files[f.Path]) != string(want) {
		changed[f.Path] = want
	}
}

// Apply implements settings.Provider. The service writes an authoritative
// provider's changes through Enforce, so Apply never runs.
func (*Provider) Apply(map[string][]byte, settings.Item, bool) (map[string][]byte, error) {
	return nil, fmt.Errorf("%w: instruction modules, subagents and skills are written by Enforce", settings.ErrNotAllowed)
}

// Validate implements settings.Provider; modules ship with the binary.
func (*Provider) Validate(kind string, _ map[string]string) (settings.Item, error) {
	return settings.Item{}, settings.Invalidf("%s items cannot be added here; they ship with orch (internal/install/modules and internal/install/assets)", kind)
}

// Describe implements settings.Provider.
func (*Provider) Describe(_ string, payload json.RawMessage) (string, string) {
	var m Payload
	if json.Unmarshal(payload, &m) != nil {
		return "", ""
	}
	summary := m.Title
	if m.Description != "" {
		summary += ": " + m.Description
	}
	return m.Group, summary
}
