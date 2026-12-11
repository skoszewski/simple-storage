package recordfs_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/files/localfs"
	"github.com/skoszewski/simple-storage/files/memfs"
	"github.com/skoszewski/simple-storage/records"
	"github.com/skoszewski/simple-storage/records/recordfs"
)

// helperEnv names the directory and key prefix of the objects a helper process puts.
const helperEnv = "RECORD_HELPER"

type item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type counter struct {
	Number int `json:"number"`
	Count  int `json:"count"`
}

type user struct {
	Name  string   `json:"name,omitempty"`
	Roles []string `json:"roles"`
}

var itemsKeyed = opts{Key: "id"}

// opts are the layout, key and escaping of a collection whose file name is its name.
type opts struct {
	Format     recordfs.Format
	Member     string
	Container  recordfs.Container
	Key        string
	EscapeHTML bool
}

// collection opens the collection name of files with o.
func collection[T any](fsys files.Files, name string, o opts) (*records.Collection[T], error) {
	d, err := recordfs.Open(fsys, recordfs.Options{
		Name:       "{name}",
		Layout:     recordfs.Layout{Format: o.Format, Member: o.Member, Container: o.Container},
		EscapeHTML: o.EscapeHTML,
	})
	if err != nil {
		return nil, err
	}
	return records.Open[T](d, name, records.Options{Key: o.Key})
}

func open[T any](t *testing.T, fsys files.Files, name string, o opts) *records.Collection[T] {
	t.Helper()
	c, err := collection[T](fsys, name, o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMain(m *testing.M) {
	if v := os.Getenv(helperEnv); v != "" {
		dir, prefix := filepath.Dir(v), filepath.Base(v)
		fsys, err := localfs.Open(dir, files.Options{LockTimeout: time.Minute})
		if err == nil {
			var c *records.Collection[item]
			c, err = collection[item](fsys, "db.json", itemsKeyed)
			for i := 0; err == nil && i < 25; i++ {
				if err = c.Put(item{ID: prefix + strconv.Itoa(i), Name: prefix}); err != nil {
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

func openFiles(t *testing.T) (files.Files, string) {
	t.Helper()
	dir := t.TempDir()
	fsys, err := localfs.Open(dir, files.Options{LockTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fsys.Close() })
	return fsys, dir
}

func write(t *testing.T, fsys files.Files, name, data string) {
	t.Helper()
	if err := fsys.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, fsys files.Files, name, want string) {
	t.Helper()
	got, err := fsys.ReadFile(name)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %v\n%s\nwant\n%s", name, err, got, want)
	}
}

func wantList[T any](t *testing.T, c *records.Collection[T], want string) {
	t.Helper()
	list, err := c.List()
	if err != nil || fmt.Sprint(list) != want {
		t.Fatalf("List = %v, %v, want %s", list, err, want)
	}
}

// layouts are the JSON layouts of the same two items, with the options that read them.
var layouts = []struct {
	name, data string
	opts       opts
}{
	{"array", `[{"id": "0A", "name": "web"}, {"id": "0B", "name": "mail"}]`, opts{Key: "id"}},
	{"map", `{"0A": {"name": "web"}, "0B": {"name": "mail"}}`, opts{Container: recordfs.Map, Key: "id"}},
	{"member array", `{"items": [{"id": "0A", "name": "web"}, {"id": "0B", "name": "mail"}]}`,
		opts{Member: "items", Key: "id"}},
	{"member map", `{"items": {"0A": {"name": "web"}, "0B": {"name": "mail"}}}`,
		opts{Member: "items", Container: recordfs.Map, Key: "id"}},
	{"wrapper", `{"version": 2, "items": [{"id": "0A", "name": "web"}, {"id": "0B", "name": "mail"}], "owner": "admin"}`,
		opts{Member: "items", Key: "id"}},
	{"jsonl", "{\"id\":\"0A\",\"name\":\"web\"}\n{\"id\":\"0B\",\"name\":\"mail\"}\n",
		opts{Format: recordfs.JSONL, Key: "id"}},
}

// backends are the files drivers the layout tests run on.
var backends = []struct {
	name string
	open func(t *testing.T) files.Files
}{
	{"localfs", func(t *testing.T) files.Files { fsys, _ := openFiles(t); return fsys }},
	{"memfs", func(t *testing.T) files.Files { return memfs.New(files.Options{}) }},
}

func TestLayouts(t *testing.T) {
	for _, b := range backends {
		for _, l := range layouts {
			t.Run(b.name+"/"+l.name, func(t *testing.T) {
				fsys := b.open(t)
				write(t, fsys, "db", l.data)
				c := open[item](t, fsys, "db", l.opts)
				wantList(t, c, "[{0A web} {0B mail}]")
				if v, err := c.At(1); err != nil || v.ID != "0B" {
					t.Fatalf("At(1) = %v, %v", v, err)
				}
				if _, err := c.At(2); !errors.Is(err, records.ErrNotFound) {
					t.Fatalf("At(2): %v", err)
				}
				if v, err := c.Get("0A"); err != nil || v.Name != "web" {
					t.Fatalf("Get(0A) = %v, %v", v, err)
				}
				if _, err := c.Get("0C"); !errors.Is(err, records.ErrNotFound) {
					t.Fatalf("Get(0C): %v", err)
				}
				if err := c.Put(item{ID: "0A", Name: "www"}); err != nil {
					t.Fatal(err)
				}
				if err := c.Put(item{ID: "0C", Name: "vpn"}); err != nil {
					t.Fatal(err)
				}
				if err := c.Delete("0B"); err != nil {
					t.Fatal(err)
				}
				wantList(t, c, "[{0A www} {0C vpn}]")
				if err := c.Delete("0B"); !errors.Is(err, records.ErrNotFound) {
					t.Fatalf("second Delete(0B): %v", err)
				}
			})
		}
	}
}

func TestLayoutFiles(t *testing.T) {
	want := []string{
		"[\n  {\n    \"id\": \"0A\",\n    \"name\": \"www\"\n  },\n  {\n    \"id\": \"0B\",\n    \"name\": \"mail\"\n  }\n]\n",
		"{\n  \"0A\": {\n    \"name\": \"www\"\n  },\n  \"0B\": {\n    \"name\": \"mail\"\n  }\n}\n",
		"{\n  \"items\": [\n    {\n      \"id\": \"0A\",\n      \"name\": \"www\"\n    },\n    {\n      \"id\": \"0B\",\n      \"name\": \"mail\"\n    }\n  ]\n}\n",
		"{\n  \"items\": {\n    \"0A\": {\n      \"name\": \"www\"\n    },\n    \"0B\": {\n      \"name\": \"mail\"\n    }\n  }\n}\n",
		"{\n  \"version\": 2,\n  \"items\": [\n    {\n      \"id\": \"0A\",\n      \"name\": \"www\"\n    },\n    {\n      \"id\": \"0B\",\n      \"name\": \"mail\"\n    }\n  ],\n  \"owner\": \"admin\"\n}\n",
		"{\"id\":\"0A\",\"name\":\"www\"}\n{\"id\":\"0B\",\"name\":\"mail\"}\n",
	}
	for _, b := range backends {
		for i, l := range layouts {
			t.Run(b.name+"/"+l.name, func(t *testing.T) {
				fsys := b.open(t)
				write(t, fsys, "db", l.data)
				c := open[item](t, fsys, "db", l.opts)
				if err := c.Put(item{ID: "0A", Name: "www"}); err != nil {
					t.Fatal(err)
				}
				wantFile(t, fsys, "db", want[i])
			})
		}
	}
}

func TestNewFiles(t *testing.T) {
	fsys, dir := openFiles(t)
	for i, l := range layouts {
		name := "new" + strconv.Itoa(i)
		c := open[item](t, fsys, name, l.opts)
		wantList(t, c, "[]")
		if err := c.Append(item{ID: "0A", Name: "web"}); err != nil {
			t.Fatal(err)
		}
		wantList(t, c, "[{0A web}]")
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: mode %v, %v, want private", l.name, info, err)
		}
	}
}

func TestNoKey(t *testing.T) {
	fsys, _ := openFiles(t)
	c := open[item](t, fsys, "db.json", opts{})
	if err := c.Append(item{ID: "0A"}, item{ID: "0A"}); err != nil {
		t.Fatal(err)
	}
	wantList(t, c, "[{0A } {0A }]")
	if _, err := c.Get("0A"); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Get without a key: %v", err)
	}
	if err := c.Put(item{ID: "0A"}); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Put without a key: %v", err)
	}
	if v, err := c.At(1); err != nil || v.ID != "0A" {
		t.Fatalf("At(1) = %v, %v", v, err)
	}
	m := open[item](t, fsys, "map.json", opts{Container: recordfs.Map})
	write(t, fsys, "map.json", `{"0A": {"id": "x", "name": "web"}}`)
	if v, err := m.Get("0A"); err != nil || v.Name != "web" {
		t.Fatalf("Get by member name without a key field = %v, %v", v, err)
	}
	if err := m.Append(item{ID: "0B"}); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Append to a map without a key field: %v", err)
	}
}

func TestMapKeyField(t *testing.T) {
	fsys, _ := openFiles(t)
	write(t, fsys, "users-data.json", "{\n  \"users\": {}\n}\n")
	c := open[user](t, fsys, "users-data.json", opts{Member: "users", Container: recordfs.Map, Key: "name"})
	wantList(t, c, "[]")
	if err := c.Put(user{Name: "u01", Roles: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, fsys, "users-data.json", "{\n  \"users\": {\n    \"u01\": {\n      \"roles\": [\n        \"read\"\n      ]\n    }\n  }\n}\n")
	if v, err := c.Get("u01"); err != nil || v.Name != "u01" {
		t.Fatalf("Get(u01) = %v, %v, want the member name in Name", v, err)
	}
	if err := c.Put(user{Roles: []string{"x"}}); !errors.Is(err, records.ErrInvalidKey) {
		t.Fatalf("Put without a name: %v", err)
	}
}

func TestNumericKeys(t *testing.T) {
	fsys, _ := openFiles(t)
	c := open[counter](t, fsys, "counters-data.json", opts{Member: "counters", Key: "number"})
	for n := 1; n <= 3; n++ {
		if err := c.Put(counter{Number: n, Count: n - 1}); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := c.Get("2"); err != nil || v.Count != 1 {
		t.Fatalf("Get(2) = %v, %v", v, err)
	}
	if err := c.Append(counter{Number: 3}); !errors.Is(err, records.ErrExists) {
		t.Fatalf("Append of an existing key: %v", err)
	}
}

func TestErrors(t *testing.T) {
	fsys, _ := openFiles(t)
	if _, err := collection[item](fsys, "db.jsonl", opts{Format: recordfs.JSONL, Member: "items"}); !errors.Is(err, records.ErrFormat) {
		t.Fatalf("JSONL with a member: %v", err)
	}
	c := open[item](t, fsys, "db.json", itemsKeyed)
	if err := c.Put(item{Name: "no id"}); !errors.Is(err, records.ErrInvalidKey) {
		t.Fatalf("Put without a key value: %v", err)
	}
	write(t, fsys, "dup.json", `[{"id": "0A"}, {"id": "0A"}]`)
	if _, err := open[item](t, fsys, "dup.json", itemsKeyed).List(); err == nil {
		t.Fatal("List of a JSON array with a repeated key succeeded")
	}
	write(t, fsys, "obj.json", `{"id": "0A"}`)
	if _, err := open[item](t, fsys, "obj.json", itemsKeyed).List(); !errors.Is(err, records.ErrFormat) {
		t.Fatalf("an object read as an array: %v", err)
	}
}

func TestJSONL(t *testing.T) {
	fsys, dir := openFiles(t)
	c := open[item](t, fsys, "db.jsonl", opts{Format: recordfs.JSONL, Key: "id"})
	if err := c.Append(item{ID: "0A", Name: "web"}); err != nil {
		t.Fatal(err)
	}
	before, _ := fsys.ReadFile("db.jsonl")
	beforeInfo, _ := os.Stat(filepath.Join(dir, "db.jsonl"))
	if err := c.Append(item{ID: "0A", Name: "www"}, item{ID: "0B", Name: "mail"}); err != nil {
		t.Fatal(err)
	}
	after, _ := fsys.ReadFile("db.jsonl")
	afterInfo, _ := os.Stat(filepath.Join(dir, "db.jsonl"))
	if !os.SameFile(beforeInfo, afterInfo) || string(after[:len(before)]) != string(before) {
		t.Fatal("Append rewrote the file")
	}
	wantList(t, c, "[{0A www} {0B mail}]")
	f, err := os.OpenFile(filepath.Join(dir, "db.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"id":"0C","subj`)
	f.Close()
	wantList(t, c, "[{0A www} {0B mail}]")
	all := open[item](t, fsys, "db.jsonl", opts{Format: recordfs.JSONL})
	wantList(t, all, "[{0A web} {0A www} {0B mail}]")
}

func TestConcurrentPuts(t *testing.T) {
	fsys, dir := openFiles(t)
	c := open[item](t, fsys, "db.json", itemsKeyed)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 10 {
				if err := c.Put(item{ID: fmt.Sprintf("g%d-%d", g, i), Name: "x"}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	var cmds []*exec.Cmd
	for p := range 3 {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), helperEnv+"="+filepath.Join(dir, "p"+strconv.Itoa(p)+"-"))
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	wg.Wait()
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	list, err := c.List()
	if err != nil || len(list) != 40+75 {
		t.Fatalf("List after concurrent Puts has %d objects, %v, want 115", len(list), err)
	}
}

func TestNoHTMLEscaping(t *testing.T) {
	fsys, _ := openFiles(t)
	c := open[item](t, fsys, "db.json", opts{Member: "items", Key: "id"})
	if err := c.Put(item{ID: "0A", Name: "a&b <c>"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, fsys, "db.json", "{\n  \"items\": [\n    {\n      \"id\": \"0A\",\n      \"name\": \"a&b <c>\"\n    }\n  ]\n}\n")
	m := open[user](t, fsys, "map.json", opts{Container: recordfs.Map, Key: "name"})
	if err := m.Put(user{Name: "u&1", Roles: []string{"<all>"}}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, fsys, "map.json", "{\n  \"u&1\": {\n    \"roles\": [\n      \"<all>\"\n    ]\n  }\n}\n")
	if v, err := m.Get("u&1"); err != nil || v.Name != "u&1" {
		t.Fatalf("Get(t&1) = %v, %v", v, err)
	}
}

func TestEscapeHTML(t *testing.T) {
	fsys, _ := openFiles(t)
	c := open[item](t, fsys, "db.json", opts{Key: "id", EscapeHTML: true})
	if err := c.Put(item{ID: "0A", Name: "a&b <c>"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, fsys, "db.json", "[\n  {\n    \"id\": \"0A\",\n    \"name\": \"a\\u0026b \\u003cc\\u003e\"\n  }\n]\n")
	m := open[user](t, fsys, "map.json", opts{Container: recordfs.Map, Key: "name", EscapeHTML: true})
	if err := m.Put(user{Name: "u&1", Roles: []string{"<all>"}}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, fsys, "map.json", "{\n  \"u\\u00261\": {\n    \"roles\": [\n      \"\\u003call\\u003e\"\n    ]\n  }\n}\n")
	if v, err := m.Get("u&1"); err != nil || v.Name != "u&1" || v.Roles[0] != "<all>" {
		t.Fatalf("Get(t&1) = %v, %v", v, err)
	}
}

func TestFileNames(t *testing.T) {
	fsys, _ := openFiles(t)
	if err := fsys.Mkdir("archive", 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := recordfs.Open(fsys, recordfs.Options{
		Name:    "{name}-data.{ext}",
		Layout:  recordfs.Layout{Format: recordfs.JSONL},
		Layouts: map[string]recordfs.Layout{"items": {Member: "items"}, "archive/counters": {}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"items", "archive/items", "archive/counters", "events"} {
		c, err := records.Open[item](d, name, records.Options{Key: "id"})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Append(item{ID: "0A", Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	wantFile(t, fsys, "items-data.json", "{\n  \"items\": [\n    {\n      \"id\": \"0A\",\n      \"name\": \"items\"\n    }\n  ]\n}\n")
	wantFile(t, fsys, "archive/items-data.json", "{\n  \"items\": [\n    {\n      \"id\": \"0A\",\n      \"name\": \"archive/items\"\n    }\n  ]\n}\n")
	wantFile(t, fsys, "archive/counters-data.json", "[\n  {\n    \"id\": \"0A\",\n    \"name\": \"archive/counters\"\n  }\n]\n")
	wantFile(t, fsys, "events-data.jsonl", "{\"id\":\"0A\",\"name\":\"events\"}\n")
	if _, err := recordfs.Open(fsys, recordfs.Options{Name: "db.json"}); err == nil {
		t.Fatal("a template without {name} was accepted")
	}
	d, _ = recordfs.Open(fsys, recordfs.Options{})
	if c, err := records.Open[item](d, "plain", records.Options{}); err != nil || c.Append(item{ID: "0A"}) != nil {
		t.Fatalf("default template: %v", err)
	}
	if _, err := fsys.Stat("plain.json"); err != nil {
		t.Fatalf("default template: %v", err)
	}
}
