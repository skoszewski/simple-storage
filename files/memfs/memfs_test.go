package memfs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/skoszewski/simple-storage"
	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/files/memfs"
)

func want(t *testing.T, fsys files.Files, name, data string) {
	t.Helper()
	got, err := fsys.ReadFile(name)
	if err != nil || string(got) != data {
		t.Fatalf("%s = %q, %v, want %q", name, got, err, data)
	}
}

func TestCopyOnWrite(t *testing.T) {
	fsys := memfs.New(files.Options{})
	if err := fsys.WriteFile("a", []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	r, err := fsys.Open("a")
	if err != nil {
		t.Fatal(err)
	}
	f, err := fsys.OpenFile("a", files.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 3)
	if _, err := io.ReadFull(f, buf); err != nil || string(buf) != "old" {
		t.Fatalf("write handle read %q, %v", buf, err)
	}
	if _, err := f.Write([]byte("+new")); err != nil {
		t.Fatal(err)
	}
	want(t, fsys, "a", "old")
	if info, _ := fsys.Stat("a"); info.Size() != 3 {
		t.Fatalf("Stat during a write: size %d", info.Size())
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, fsys, "a", "old+new")
	if data, _ := io.ReadAll(r); string(data) != "old" {
		t.Fatalf("read handle opened before the commit read %q", data)
	}
	if info, _ := fsys.Stat("a"); info.Mode() != 0o640 || info.Size() != 7 {
		t.Fatalf("Stat after the commit: %v %d", info.Mode(), info.Size())
	}
	if err := f.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("second Close: %v", err)
	}
}

func TestFailedWriteCommitsNothing(t *testing.T) {
	fsys := memfs.New(files.Options{})
	fsys.WriteFile("a", []byte("keep"), 0o600)
	f, _ := fsys.OpenFile("a", files.O_WRONLY|files.O_TRUNC, 0)
	f.Write([]byte("lost"))
	if _, err := f.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative seek succeeded")
	}
	if err := f.Close(); err == nil {
		t.Fatal("Close after a failed seek succeeded")
	}
	want(t, fsys, "a", "keep")
	if g, err := fsys.OpenFile("a", files.O_WRONLY, 0); err != nil {
		t.Fatalf("the lock was not released: %v", err)
	} else {
		g.Close()
	}
}

func TestBackup(t *testing.T) {
	fsys := memfs.New(files.Options{})
	fsys.WriteFile("a", []byte("v1"), 0o600)
	for _, v := range []string{"v2", "v3"} {
		f, err := fsys.OpenFile("a", files.O_WRONLY|files.O_TRUNC|files.O_BACKUP, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(v))
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	want(t, fsys, "a", "v3")
	want(t, fsys, "a.bak", "v2")
	entries, _ := fsys.ReadDir(".")
	if fmt.Sprint(names(entries)) != "[a a.bak]" {
		t.Fatalf("ReadDir = %v", names(entries))
	}
}

func TestAppend(t *testing.T) {
	fsys := memfs.New(files.Options{})
	fsys.WriteFile("log", []byte("1\n"), 0o600)
	f, err := fsys.OpenFile("log", files.O_WRONLY|files.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Seek(0, io.SeekStart)
	f.Write([]byte("2\n"))
	want(t, fsys, "log", "1\n")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, fsys, "log", "1\n2\n")
}

func TestLocks(t *testing.T) {
	fsys := memfs.New(files.Options{LockTimeout: 20 * time.Millisecond})
	fsys.WriteFile("a", []byte("x"), 0o600)
	f, err := fsys.Create("a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.OpenFile("a", files.O_WRONLY, 0); !errors.Is(err, storage.ErrLocked) {
		t.Fatalf("second writer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fsys.OpenFileContext(ctx, "a", files.O_WRONLY, 0); !errors.Is(err, storage.ErrLocked) || !errors.Is(err, context.Canceled) {
		t.Fatalf("writer with a done context: %v", err)
	}
	if _, err := fsys.ReadFile("a"); err != nil {
		t.Fatalf("read of a locked file: %v", err)
	}
	f.Close()

	fsys = memfs.New(files.Options{LockTimeout: time.Minute})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			f, err := fsys.OpenFile("n", files.O_RDWR|files.O_CREATE, 0o600)
			if err != nil {
				t.Error(err)
				return
			}
			f.Seek(0, io.SeekEnd)
			fmt.Fprintf(f, "%d,", i)
			if err := f.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	data, _ := fsys.ReadFile("n")
	if n := strings.Count(string(data), ","); n != 20 {
		t.Fatalf("%d of 20 writes kept: %q", n, data)
	}
}

func TestOpenFlags(t *testing.T) {
	fsys := memfs.New(files.Options{})
	if _, err := fsys.OpenFile("a", files.O_WRONLY, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file without O_CREATE: %v", err)
	}
	fsys.WriteFile("a", nil, 0o600)
	if _, err := fsys.OpenFile("a", files.O_WRONLY|files.O_CREATE|files.O_EXCL, 0); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("O_EXCL on an existing file: %v", err)
	}
	if _, err := fsys.OpenFile("a", files.O_RDONLY|files.O_CREATE, 0); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("read-only with O_CREATE: %v", err)
	}
	r, _ := fsys.Open("a")
	if _, err := r.Write([]byte("x")); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("write to a read handle: %v", err)
	}
	w, _ := fsys.OpenFile("a", files.O_WRONLY, 0)
	if _, err := w.Read(make([]byte, 1)); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("read from a write-only handle: %v", err)
	}
	w.Close()
	for _, name := range []string{"/a", "../a", "a/", ""} {
		if _, err := fsys.Stat(name); !errors.Is(err, fs.ErrInvalid) {
			t.Fatalf("Stat(%q): %v", name, err)
		}
	}
}

func TestDirectories(t *testing.T) {
	fsys := memfs.New(files.Options{})
	if err := fsys.WriteFile("d/a", nil, 0o600); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("write in a missing directory: %v", err)
	}
	if err := fsys.MkdirAll("d/e", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Mkdir("d", 0o750); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Mkdir of an existing directory: %v", err)
	}
	fsys.WriteFile("d/e/f", []byte("x"), 0o600)
	fsys.WriteFile("d/b", []byte("y"), 0o600)
	if err := fsys.MkdirAll("d/b/c", 0o750); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("MkdirAll through a file: %v", err)
	}
	entries, err := fsys.ReadDir("d")
	if err != nil || fmt.Sprint(names(entries)) != "[b e]" || !entries[1].IsDir() {
		t.Fatalf("ReadDir(d) = %v, %v", names(entries), err)
	}
	dir, _ := fsys.Open("d")
	if first, err := dir.ReadDir(1); err != nil || len(first) != 1 {
		t.Fatalf("ReadDir(1) = %v, %v", first, err)
	}
	if rest, _ := dir.ReadDir(1); len(rest) != 1 {
		t.Fatalf("second ReadDir(1) = %v", rest)
	}
	if _, err := dir.ReadDir(1); err != io.EOF {
		t.Fatalf("third ReadDir(1): %v", err)
	}
	if _, err := fsys.ReadFile("d"); !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("ReadFile of a directory: %v", err)
	}
	if err := fsys.Remove("d"); !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("Remove of a full directory: %v", err)
	}
	if err := fsys.Rename("d", "d/e/g"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("Rename into itself: %v", err)
	}
	if err := fsys.Rename("d", "x"); err != nil {
		t.Fatal(err)
	}
	want(t, fsys, "x/e/f", "x")
	if err := fsys.Rename("x/b", "x/e/f"); err != nil {
		t.Fatal(err)
	}
	want(t, fsys, "x/e/f", "y")
	if err := fsys.RemoveAll("x"); err != nil {
		t.Fatal(err)
	}
	if err := fsys.RemoveAll("x"); err != nil {
		t.Fatalf("RemoveAll of a missing name: %v", err)
	}
	if _, err := fsys.Stat("x"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat after RemoveAll: %v", err)
	}
}

func TestClose(t *testing.T) {
	fsys := memfs.New(files.Options{})
	f, _ := fsys.Create("a")
	fsys.Close()
	if _, err := fsys.ReadFile("a"); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("ReadFile after Close: %v", err)
	}
	if _, err := f.Write([]byte("x")); err != nil {
		t.Fatalf("write to a handle opened before Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close of a handle opened before Close: %v", err)
	}
}

func names(entries []fs.DirEntry) []string {
	var list []string
	for _, e := range entries {
		list = append(list, e.Name())
	}
	return list
}
