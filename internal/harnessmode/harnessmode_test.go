package harnessmode

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Mode
		ok   bool
	}{
		{"on", On, true}, {"record_only", RecordOnly, true}, {"off\n", Off, true},
		{"", "", false}, {"OFF", "", false}, {"quiet", "", false},
	} {
		got, ok := Parse(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Parse(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestQuietAndRecords(t *testing.T) {
	for _, tc := range []struct {
		m              Mode
		quiet, records bool
	}{{On, false, true}, {RecordOnly, true, true}, {Off, true, false}} {
		if tc.m.Quiet() != tc.quiet || tc.m.Records() != tc.records {
			t.Errorf("%s: quiet %v records %v", tc.m, tc.m.Quiet(), tc.m.Records())
		}
	}
	if len(Modes) != 3 {
		t.Fatalf("Modes = %v", Modes)
	}
}

func TestWriteRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	for _, m := range Modes {
		if err := Write(dir, m); err != nil {
			t.Fatal(err)
		}
		got, err := Read(dir)
		if err != nil || got != m {
			t.Fatalf("Read = %q, %v; want %q", got, err, m)
		}
	}
	st, err := os.Stat(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode file is %v, want owner-only", st.Mode().Perm())
	}
	if err := Write(dir, "sideways"); err == nil {
		t.Fatal("wrote an unknown mode")
	}
	if err := Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir); err != nil {
		t.Fatalf("removing a missing file: %v", err)
	}
	if _, err := Read(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Read after Remove = %v", err)
	}
}

func TestWriteFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(file, "data"), On); err == nil {
		t.Fatal("wrote under a file")
	}
}

func TestReadRefuses(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"symlink": func(t *testing.T, dir string) {
			target := filepath.Join(dir, "target")
			if err := os.WriteFile(target, []byte("off"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, Path(dir)); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, dir string) {
			if err := os.Mkdir(Path(dir), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"oversize": func(t *testing.T, dir string) {
			if err := os.WriteFile(Path(dir), []byte(strings.Repeat("o", maxFile+1)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"unknown": func(t *testing.T, dir string) {
			if err := os.WriteFile(Path(dir), []byte("sideways"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			setup(t, dir)
			if m, err := Read(dir); err == nil {
				t.Fatalf("Read = %q, want an error", m)
			}
		})
	}
}

// TestCurrent: the file is trusted only to say On; anything else is
// confirmed against the store, and an unreadable store means On.
func TestCurrent(t *testing.T) {
	stored := func(m Mode, err error) func() (Mode, error) {
		return func() (Mode, error) { return m, err }
	}
	failing := errors.New("locked")
	cases := []struct {
		name   string
		file   Mode // "" for none
		stored func() (Mode, error)
		want   Mode
	}{
		{"file on skips the store", On, func() (Mode, error) { t.Fatal("asked the store"); return "", nil }, On},
		{"file off confirmed", Off, stored(Off, nil), Off},
		{"planted file off, store on", Off, stored(On, nil), On},
		{"planted file record_only, store on", RecordOnly, stored(On, nil), On},
		{"no file reads the store", "", stored(RecordOnly, nil), RecordOnly},
		{"store error is on", "", stored("", failing), On},
		{"store garbage is on", "", stored("sideways", nil), On},
		{"no store is on", "", nil, On},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				if err := Write(dir, tc.file); err != nil {
					t.Fatal(err)
				}
			}
			if got := Current(dir, tc.stored); got != tc.want {
				t.Fatalf("Current = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestLoad reads this machine's orch: with no data at all it is On.
func TestLoad(t *testing.T) {
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	if got := Load(); got != On {
		t.Fatalf("Load = %q", got)
	}
}
