package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestOpenEmptyAndPersist(t *testing.T) {
	dir := t.TempDir()
	s, notes, err := Open(dir)
	if err != nil || len(notes) != 0 || !s.Persistent() {
		t.Fatalf("open: %v %v", notes, err)
	}
	yes := true
	err = s.Update(func(st *State) error {
		st.Paused = true
		st.Overrides["app.example.com"] = HostOverride{Disabled: true, NoTLSVerify: &yes}
		st.Overrides["noop.example.com"] = HostOverride{}
		st.Rules = append(st.Rules, Rule{ID: "r1", Hostname: "ssh.example.com", Service: "ssh://host:22"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}

	again, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := again.Snapshot()
	if !st.Paused || len(st.Rules) != 1 || !st.Overrides["app.example.com"].Disabled || *st.Overrides["app.example.com"].NoTLSVerify != true {
		t.Fatalf("reloaded %+v", st)
	}
	if _, ok := st.Overrides["noop.example.com"]; ok {
		t.Fatal("empty override kept")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	s, _, _ := Open("")
	_ = s.Update(func(st *State) error { st.Rules = append(st.Rules, Rule{ID: "a"}); return nil })
	snap := s.Snapshot()
	snap.Rules[0].ID = "changed"
	snap.Overrides["x"] = HostOverride{Disabled: true}
	if s.Snapshot().Rules[0].ID != "a" || len(s.Snapshot().Overrides) != 0 {
		t.Fatal("snapshot aliases the store")
	}
}

func TestFailedUpdateChangesNothing(t *testing.T) {
	s, _, _ := Open(t.TempDir())
	want := errors.New("no")
	if err := s.Update(func(st *State) error { st.Paused = true; return want }); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if s.Snapshot().Paused {
		t.Fatal("state changed")
	}
}

func TestInvalidStateFailsClosedAndStaysInPlace(t *testing.T) {
	for _, tt := range []struct {
		name, data, want string
	}{
		{"corrupt JSON", "{not json", "invalid JSON"},
		{"future version", `{"version":9,"paused":true}`, "unsupported version"},
		{"missing version", `{"paused":true}`, "unsupported version"},
		{"null", "null", "unsupported version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				s, _, err := Open(dir)
				if s != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("open should fail closed: %v", err)
				}
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tt.data {
				t.Fatalf("original state altered: %q, %v", got, err)
			}
		})
	}
}

func TestReadOnlyDirectoryKeepsMemoryState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o500)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	s, notes, err := Open(dir)
	if err != nil || s.Persistent() || len(notes) != 1 {
		t.Fatalf("%v %v %v", s.Persistent(), notes, err)
	}
	if err := s.Update(func(st *State) error { st.Paused = true; return nil }); err != nil || !s.Snapshot().Paused {
		t.Fatal("memory update failed")
	}
}

func TestHistoryIsCapped(t *testing.T) {
	s, _, _ := Open(t.TempDir())
	for i := range MaxHistory + 5 {
		if err := s.AddRun(Run{ID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	h := s.Snapshot().History
	if len(h) != MaxHistory || h[0].ID != fmt.Sprint(MaxHistory+4) {
		t.Fatalf("len %d first %s", len(h), h[0].ID)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	s, _, _ := Open(t.TempDir())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Update(func(st *State) error {
				st.Rules = append(st.Rules, Rule{ID: fmt.Sprint(i)})
				return nil
			})
		}()
	}
	wg.Wait()
	if n := len(s.Snapshot().Rules); n != 20 {
		t.Fatalf("lost updates: %d", n)
	}
}

func TestNewID(t *testing.T) {
	if a, b := NewID(), NewID(); len(a) != 16 || a == b {
		t.Fatalf("%s %s", a, b)
	}
}
