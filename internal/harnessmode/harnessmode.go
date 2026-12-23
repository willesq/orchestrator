// Package harnessmode is the harness integration switch (harness.mode). On,
// orch works as usual. Disabled, every harness stays wired (hooks, MCP
// servers, instruction imports) but sessions get nothing back from orch:
// record_only keeps recording sessions into memory, off records nothing.
//
// orchd keeps the stored mode in a small file beside orch.db, so the hooks,
// which run on every tool call, read it without opening the store.
package harnessmode

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/paths"
)

// Mode is one state of the switch.
type Mode string

// The modes.
const (
	// On is orch's usual behaviour, the default.
	On Mode = "on"
	// RecordOnly returns nothing to sessions but keeps recording them.
	RecordOnly Mode = "record_only"
	// Off returns nothing to sessions and records nothing.
	Off Mode = "off"
)

// Modes lists every mode, in the order clients offer them.
var Modes = []Mode{On, RecordOnly, Off}

// Parse returns the mode named s.
func Parse(s string) (Mode, bool) {
	m := Mode(strings.TrimSpace(s))
	switch m {
	case On, RecordOnly, Off:
		return m, true
	}
	return "", false
}

// Quiet reports whether sessions get nothing back from orch.
func (m Mode) Quiet() bool { return m == RecordOnly || m == Off }

// Records reports whether sessions are still recorded into memory.
func (m Mode) Records() bool { return m != Off }

// fileName is the mode file in orch's data directory.
const fileName = "harness_mode"

// maxFile bounds what is read of the mode file; the longest mode is 11 bytes.
const maxFile = 64

// Path is the mode file in dataDir.
func Path(dataDir string) string { return filepath.Join(dataDir, fileName) }

// Write replaces the mode file in dataDir atomically, owner-only.
func Write(dataDir string, m Mode) error {
	if _, ok := Parse(string(m)); !ok {
		return fmt.Errorf("unknown harness mode %q", m)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".harness_mode-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.WriteString(string(m) + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, Path(dataDir))
}

// Remove deletes the mode file in dataDir; one already gone is no error.
func Remove(dataDir string) error {
	if err := os.Remove(Path(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Read reads the mode file in dataDir. A link or other non-regular file is
// refused rather than followed.
func Read(dataDir string) (Mode, error) {
	f, err := os.OpenFile(Path(dataDir), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		return "", err
	case !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file", fileName)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	switch {
	case err != nil:
		return "", err
	case len(b) > maxFile:
		return "", fmt.Errorf("%s is over %d bytes", fileName, maxFile)
	}
	m, ok := Parse(string(b))
	if !ok {
		return "", fmt.Errorf("%s holds no known mode", fileName)
	}
	return m, nil
}

// Current is the mode in force: the file's when it says On, otherwise the
// stored mode. On when neither can be read.
//
// Reason: agents can write files in orch's data directory, so the file is
// trusted only to say On, which changes nothing. A file saying a session
// should go quiet, or none at all, is confirmed against orch.db (stored),
// so a planted file can never stop recording or the guard. When the store
// cannot be read either, orch keeps working as usual rather than dropping
// sessions' memory.
func Current(dataDir string, stored func() (Mode, error)) Mode {
	if m, err := Read(dataDir); err == nil && m == On {
		return On
	}
	if stored == nil {
		return On
	}
	m, err := stored()
	if err != nil {
		return On
	}
	if _, ok := Parse(string(m)); !ok {
		return On
	}
	return m
}

// Load is the mode in force for this machine's orch (Current over orch's
// data directory and orch.db), for the processes that cannot ask orchd:
// orch-hook and the MCP servers.
func Load() Mode {
	return Current(paths.DataDir(), func() (Mode, error) {
		raw, err := config.HarnessMode()
		return Mode(raw), err
	})
}
