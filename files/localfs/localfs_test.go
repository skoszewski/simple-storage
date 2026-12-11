package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skoszewski/simple-storage"
	"github.com/skoszewski/simple-storage/files"
)

// helperEnv names the directory a helper process increments the counter of.
const helperEnv = "LOCALFS_HELPER_DIR"

func TestMain(m *testing.M) {
	if dir := os.Getenv(helperEnv); dir != "" {
		s, err := Open(dir, files.Options{LockTimeout: time.Minute})
		if err == nil {
			for range 25 {
				if err = increment(s, "counter"); err != nil {
					break
				}
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func open(t *testing.T, timeout time.Duration) (*store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir, files.Options{LockTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s.(*store), dir
}

func write(t *testing.T, s files.Files, name, data string) {
	t.Helper()
	if err := s.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, s files.Files, name, data string) {
	t.Helper()
	got, err := s.ReadFile(name)
	if err != nil || string(got) != data {
		t.Fatalf("ReadFile(%q) = %q, %v, want %q", name, got, err, data)
	}
}

func wantFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, names) {
		t.Fatalf("files %q, want %q", got, names)
	}
}

// increment adds 1 to the decimal number in the file name, under its lock.
func increment(s files.Files, name string) error {
	f, err := s.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	n, _ := strconv.Atoi(string(data))
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		_, err = f.Write([]byte(strconv.Itoa(n + 1)))
	}
	return errors.Join(err, f.Close())
}

// snapshot lists every path beneath dir with its mode, size and modification time.
func snapshot(t *testing.T, dir string) []string {
	t.Helper()
	var list []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		list = append(list, fmt.Sprintf("%s %v %d %d", path, info.Mode(), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestReadsWriteNothing(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "a.txt"), filepath.Join(sub, "b.json")} {
		if err := os.WriteFile(p, []byte("data of "+p), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		for _, d := range []string{sub, dir} {
			if err := os.Chmod(d, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(d, 0o755) })
		}
	}
	before := snapshot(t, dir)
	s, err := Open(dir, files.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "sub/b.json"} {
		if _, err := s.ReadFile(name); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(name); err != nil {
			t.Fatal(err)
		}
		f, err := s.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(f); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("x")); err == nil {
			t.Fatal("Write to a file open for reading succeeded")
		}
		f.Close()
	}
	if _, err := s.ReadDir("sub"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if after := snapshot(t, dir); !slices.Equal(before, after) {
		t.Fatalf("reads changed the tree:\n%q\n%q", before, after)
	}
}

func TestCopyOnWrite(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "f", "old content")
	f, err := s.OpenFile("f", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(f); string(got) != "old content" {
		t.Fatalf("handle reads %q", got)
	}
	if _, err := f.WriteAt([]byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	want(t, s, "f", "old content")
	wantFiles(t, dir, "f", "f.lock", "f.tmp")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, s, "f", "new content")
	wantFiles(t, dir, "f")
	if err := f.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("second Close = %v", err)
	}
}

func TestModes(t *testing.T) {
	s, dir := open(t, 0)
	if err := s.WriteFile("f", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "f"), 0o640); err != nil {
		t.Fatal(err)
	}
	write(t, s, "f", "y")
	if info, _ := os.Stat(filepath.Join(dir, "f")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("mode after a replace %v, want the old 0640", info.Mode())
	}
}

func TestFailedWriteCommitsNothing(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "f", "old")
	f, err := s.OpenFile("f", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("Seek to -1 succeeded")
	}
	f.Write([]byte("new"))
	if err := f.Close(); err == nil {
		t.Fatal("Close after a failed seek succeeded")
	}
	want(t, s, "f", "old")
	wantFiles(t, dir, "f")
}

func TestOpenErrors(t *testing.T) {
	s, dir := open(t, 0)
	if _, err := s.OpenFile("missing", os.O_WRONLY, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("write of a missing file without O_CREATE: %v", err)
	}
	write(t, s, "f", "x")
	if _, err := s.OpenFile("f", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); !errors.Is(err, fs.ErrExist) {
		t.Errorf("O_EXCL of an existing file: %v", err)
	}
	if _, err := s.OpenFile("f", os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o644); !errors.Is(err, fs.ErrExist) {
		t.Errorf("O_EXCL append of an existing file: %v", err)
	}
	if _, err := s.Open("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open of a missing file: %v", err)
	}
	if _, err := s.ReadFile("../outside"); err == nil {
		t.Error("ReadFile outside the directory succeeded")
	}
	wantFiles(t, dir, "f")
}

func TestBackup(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "f", "v1")
	for _, v := range []string{"v2", "v3"} {
		f, err := s.OpenFile("f", os.O_WRONLY|os.O_TRUNC|files.O_BACKUP, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(v))
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	want(t, s, "f", "v3")
	want(t, s, "f.bak", "v2")
	write(t, s, "f", "v4")
	want(t, s, "f.bak", "v2")
	wantFiles(t, dir, "f", "f.bak")
}

func TestReadDuringBackupRename(t *testing.T) {
	s, _ := open(t, 0)
	write(t, s, "f", "old")
	reached, release := make(chan struct{}), make(chan struct{})
	testHook = func(stage string) {
		if stage == "backed up" {
			close(reached)
			<-release
		}
	}
	t.Cleanup(func() { testHook = func(string) {} })
	f, err := s.OpenFile("f", os.O_WRONLY|os.O_TRUNC|files.O_BACKUP, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("new"))
	closed := make(chan error)
	go func() { closed <- f.Close() }()
	<-reached
	read := make(chan string)
	go func() {
		data, err := s.ReadFile("f")
		read <- fmt.Sprintf("%s %v", data, err)
	}()
	select {
	case got := <-read:
		t.Fatalf("read during the rename returned %q", got)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if got := <-read; got != "new <nil>" {
		t.Fatalf("read during the rename = %q, want the new file", got)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}

func TestReadOfNewFileDoesNotWait(t *testing.T) {
	s, _ := open(t, 0)
	f, err := s.Create("new")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	start := time.Now()
	if _, err := s.ReadFile("new"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile of a file being created: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("ReadFile waited %v", d)
	}
}

func TestAppend(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "log", "one\n")
	before, _ := os.Stat(filepath.Join(dir, "log"))
	f, err := s.OpenFile("log", os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("two\n")); err != nil {
		t.Fatal(err)
	}
	want(t, s, "log", "one\n")
	if info, err := s.Stat("log"); err != nil || info.Size() != 4 {
		t.Fatalf("Stat during an append: %v, %v", info, err)
	}
	r, err := s.Open("log")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); string(got) != "one\n" {
		t.Fatalf("handle during an append reads %q", got)
	}
	r.Close()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, s, "log", "one\ntwo\n")
	after, _ := os.Stat(filepath.Join(dir, "log"))
	if !os.SameFile(before, after) {
		t.Fatal("append replaced the file")
	}
	wantFiles(t, dir, "log")
}

// deadPID gives the PID of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestStaleAppendRolledBack(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "log", "abc")
	lock := lockInfo{pid: deadPID(t), host: s.host, mode: modeAppend, size: 3}
	if err := os.WriteFile(filepath.Join(dir, "log.lock"), []byte(lock.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log"), []byte("abcPARTIAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	want(t, s, "log", "abc")
	f, err := s.OpenFile("log", os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("d"))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, s, "log", "abcd")
	wantFiles(t, dir, "log")
}

func TestStaleReplaceRestoresBackup(t *testing.T) {
	s, dir := open(t, 0)
	write(t, s, "f.bak", "old")
	write(t, s, "f.tmp", "half")
	lock := lockInfo{pid: deadPID(t), host: s.host, mode: modeReplace, exists: true}
	if err := os.WriteFile(filepath.Join(dir, "f.lock"), []byte(lock.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := s.OpenFile("f", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(f); string(got) != "old" {
		t.Fatalf("file after the takeover reads %q, want the restored backup", got)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, s, "f", "old")
	wantFiles(t, dir, "f")
}

func TestLiveLockWaits(t *testing.T) {
	s, dir := open(t, 100*time.Millisecond)
	lock := lockInfo{pid: os.Getppid(), host: s.host, mode: modeReplace}
	if err := os.WriteFile(filepath.Join(dir, "f.lock"), []byte(lock.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("f", nil, 0o644); !errors.Is(err, storage.ErrLocked) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write under a live lock: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.OpenFileContext(ctx, "f", os.O_WRONLY|os.O_CREATE, 0o644); !errors.Is(err, storage.ErrLocked) || !errors.Is(err, context.Canceled) {
		t.Fatalf("write under a live lock with a cancelled context: %v", err)
	}
	other := lockInfo{pid: deadPID(t), host: s.host + "-other", mode: modeReplace}
	if err := os.WriteFile(filepath.Join(dir, "f.lock"), []byte(other.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFile("f", nil, 0o644); !errors.Is(err, storage.ErrLocked) {
		t.Fatalf("write under a lock of another host: %v", err)
	}
}

func TestWritersExclude(t *testing.T) {
	s, _ := open(t, time.Minute)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if err := increment(s, "counter"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	want(t, s, "counter", "160")
}

func TestWritersExcludeAcrossProcesses(t *testing.T) {
	s, dir := open(t, time.Minute)
	var cmds []*exec.Cmd
	for range 4 {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), helperEnv+"="+dir)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	want(t, s, "counter", "100")
	wantFiles(t, dir, "counter")
}

func TestParseLock(t *testing.T) {
	for _, l := range []lockInfo{
		{pid: 1, host: "h", mode: modeAppend, size: 7},
		{pid: 2, host: "h", mode: modeReplace, exists: true},
		{pid: 3, host: "h", mode: modeReplace},
	} {
		if got, ok := parseLock([]byte(l.String())); !ok || got != l {
			t.Errorf("parseLock(%q) = %v, %v", l.String(), got, ok)
		}
	}
	for _, s := range []string{"", "1 h append 7", "1 h append\n", "x h append 7\n", "1 h other 7\n", "1 h replace maybe\n"} {
		if _, ok := parseLock([]byte(s)); ok {
			t.Errorf("parseLock(%q) accepted", s)
		}
	}
	if strings.Count(lockInfo{pid: 1, host: "h", mode: modeAppend}.String(), "\n") != 1 {
		t.Error("a lock is not one line")
	}
}
