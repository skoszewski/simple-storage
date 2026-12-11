/*
Package recordfs is the records driver that keeps each collection in one JSON or JSONL file of a
files store. Opening the driver or a collection writes nothing, and a missing file is an empty
collection. Reads see the committed file and take no lock; Put, Delete and Append write through a
handle of the files store and exclude each other across processes.

The file name of a collection is made from its name by the template Options.Name: "{name}" is the
collection name and "{ext}" is json or jsonl by the format. A name with a slash puts the file in a
subdirectory: with the template "{name}-data.json", the collection archive/items is the file
archive/items-data.json. The layout of a collection is the entry of Options.Layouts for its
name, or else for the last element of its name, or else Options.Layout. The layouts are:

	[{"id": "0A", ...}, ...]                          Layout{}
	{"0A": {...}, ...}                                Layout{Container: Map}
	{"items": [...]}                                  Layout{Member: "items"}
	{"users": {"u01": {...}}}                         Layout{Member: "users", Container: Map}
	{"version": 2, "items": [...], ...}               Layout{Member: "items"}
	{"id":"0A",...}<newline>{"id":"0B",...}           Layout{Format: JSONL}

A JSON file holds a container of objects: an array, or an object map whose member names index its
objects. The container is the whole file, or the member Layout.Member of the file's top object,
whose other members are kept as they are. A JSONL file holds one object per line.

Every collection is indexed by position: the order of the array, the map or the lines. A
collection with a key member is also indexed by key: in an array or a JSONL file, the key is the
value of that member of each object, and a JSON array with a repeated key is an error; in a map,
it is the member name, which reads put into the key member of the object and writes take out of
it. A map is always indexed by its member names; the key member only names the field that carries
them.

Put and Delete rewrite the file. Append appends to a JSONL file in place without reading it, and
rewrites a JSON file, failing with records.ErrExists for a key the file has already. In a JSONL
file a later line with a key replaces an earlier one, and a last line without a newline is
ignored. A rewritten JSON file is indented with two spaces, keeps the order of the objects and of
their members, and ends with a newline. A new file gets Options.Perm.
*/
package recordfs

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/records"
)

// Format is the file format of a collection.
type Format int

const (
	// JSON keeps the objects in one container; it is the default.
	JSON Format = iota
	// JSONL keeps one object per line and appends in place.
	JSONL
)

// Container is the kind of the container of a JSON file.
type Container int

const (
	// Array keeps the objects in a JSON array; it is the default.
	Array Container = iota
	// Map keeps the objects in a JSON object, under their keys.
	Map
)

// DefaultName is the file name template used when Options.Name is empty.
const DefaultName = "{name}.{ext}"

// Layout is the layout of the file of a collection.
type Layout struct {
	// Format is the file format, JSON when zero.
	Format Format
	// Member names the member of the top object of a JSON file that holds the container; empty
	// means the whole file is the container.
	Member string
	// Container is the kind of container of a JSON file, Array when zero.
	Container Container
}

// Options configure the driver.
type Options struct {
	// Name is the template of the file name of a collection: "{name}" is replaced by the
	// collection name and "{ext}" by "json" or "jsonl" by the format; DefaultName when empty.
	Name string
	// Layout is the layout of a collection that Layouts does not name.
	Layout Layout
	// Layouts gives the layout of a collection by its name, or else by the last element of its
	// name.
	Layouts map[string]Layout
	// EscapeHTML writes &, < and > in the strings and names of the objects written as \u
	// escapes; false writes them as they are.
	EscapeHTML bool
	// Perm is the mode a new file is created with, before the umask; zero means 0600.
	Perm fs.FileMode
}

type driver struct {
	files files.Files
	opts  Options
}

// Open gives the driver that keeps collections in files.
func Open(fsys files.Files, opts Options) (records.Driver, error) {
	opts.Name = cmp.Or(opts.Name, DefaultName)
	opts.Perm = cmp.Or(opts.Perm, 0o600)
	if !strings.Contains(opts.Name, "{name}") {
		return nil, fmt.Errorf("recordfs: file name template %q has no {name}", opts.Name)
	}
	return &driver{files: fsys, opts: opts}, nil
}

// Collection gives the collection name, kept in the file its name makes.
func (d *driver) Collection(name, key string) (records.Store, error) {
	l, ok := d.opts.Layouts[name]
	if !ok {
		l, ok = d.opts.Layouts[path.Base(name)]
	}
	if !ok {
		l = d.opts.Layout
	}
	ext := "json"
	if l.Format == JSONL {
		ext = "jsonl"
	}
	file := strings.NewReplacer("{name}", name, "{ext}", ext).Replace(d.opts.Name)
	s := &store{files: d.files, file: file, layout: l, key: key, escape: d.opts.EscapeHTML, perm: d.opts.Perm}
	if l.Format == JSONL && (l.Member != "" || l.Container != Array) {
		return nil, s.errorf(fmt.Errorf("%w: Member and Container are for JSON files", records.ErrFormat))
	}
	return s, nil
}

// Close does nothing; the files store stays open.
func (d *driver) Close() error { return nil }

// store is one collection, kept in the file named file.
type store struct {
	files  files.Files
	file   string
	layout Layout
	key    string
	escape bool
	perm   fs.FileMode
}

// List gives every object in the order of the file.
func (s *store) List() ([]records.Record, error) {
	objs, err := s.load()
	if err != nil {
		return nil, err
	}
	for i := range objs {
		objs[i] = s.value(objs[i])
	}
	return objs, nil
}

// At gives the object at position i, counted from 0 in the order of the file.
func (s *store) At(i int) (records.Record, error) {
	objs, err := s.load()
	if err != nil {
		return records.Record{}, err
	}
	if i < 0 || i >= len(objs) {
		return records.Record{}, s.errorf(fmt.Errorf("position %d: %w", i, records.ErrNotFound))
	}
	return s.value(objs[i]), nil
}

// Get gives the object with the key.
func (s *store) Get(key string) (records.Record, error) {
	if err := s.keyed(); err != nil {
		return records.Record{}, err
	}
	objs, err := s.load()
	if err != nil {
		return records.Record{}, err
	}
	i := index(objs, key)
	if i < 0 {
		return records.Record{}, s.errorf(fmt.Errorf("%q: %w", key, records.ErrNotFound))
	}
	return s.value(objs[i]), nil
}

// Put replaces the object with the key of o where it is, or adds o at the end.
func (s *store) Put(o records.Record) error {
	if err := s.keyed(); err != nil {
		return err
	}
	o, err := s.entry(o)
	if err != nil {
		return err
	}
	return s.rewrite(func(objs []records.Record) ([]records.Record, error) {
		if i := index(objs, o.Key); i >= 0 {
			objs[i] = o
			return objs, nil
		}
		return append(objs, o), nil
	})
}

// Delete removes the object with the key.
func (s *store) Delete(key string) error {
	// A key missing from the committed file is reported without taking the lock.
	if _, err := s.Get(key); err != nil {
		return err
	}
	return s.rewrite(func(objs []records.Record) ([]records.Record, error) {
		i := index(objs, key)
		if i < 0 {
			return nil, s.errorf(fmt.Errorf("%q: %w", key, records.ErrNotFound))
		}
		return slices.Delete(objs, i, i+1), nil
	})
}

/*
Append adds the objects objs at the end. A JSONL file is appended to in place, without being read;
a JSON file is rewritten, and fails with ErrExists for a key it has already.
*/
func (s *store) Append(objs ...records.Record) error {
	added := make([]records.Record, 0, len(objs))
	for _, o := range objs {
		o, err := s.entry(o)
		if err != nil {
			return err
		}
		added = append(added, o)
	}
	if s.layout.Format == JSONL {
		return s.appendLines(added)
	}
	return s.rewrite(func(objs []records.Record) ([]records.Record, error) {
		for _, o := range added {
			if o.Key != "" && index(objs, o.Key) >= 0 {
				return nil, s.errorf(fmt.Errorf("%q: %w", o.Key, records.ErrExists))
			}
			objs = append(objs, o)
		}
		return objs, nil
	})
}

// appendLines writes the lines of objs to the end of a JSONL file in one write.
func (s *store) appendLines(objs []records.Record) error {
	var b bytes.Buffer
	for _, o := range objs {
		if err := json.Compact(&b, o.Value); err != nil {
			return s.errorf(err)
		}
		b.WriteByte('\n')
	}
	f, err := s.files.OpenFile(s.file, files.O_WRONLY|files.O_APPEND|files.O_CREATE, s.perm)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	return errors.Join(err, f.Close())
}

// keyed reports a collection that has no key.
func (s *store) keyed() error {
	if s.key == "" && !s.isMap() {
		return s.errorf(records.ErrNoKey)
	}
	return nil
}

func (s *store) isMap() bool { return s.layout.Format == JSON && s.layout.Container == Map }

/*
entry gives o as the file holds it: escaped when the driver escapes HTML, and in a map with its
key member taken out of the object to become the member name.
*/
func (s *store) entry(o records.Record) (records.Record, error) {
	if s.escape {
		var b bytes.Buffer
		json.HTMLEscape(&b, o.Value)
		o.Value = b.Bytes()
	}
	if !s.isMap() {
		return o, nil
	}
	if s.key == "" || o.Key == "" {
		return records.Record{}, s.errorf(records.ErrNoKey)
	}
	ms, err := members(o.Value)
	if err != nil {
		return records.Record{}, s.errorf(fmt.Errorf("%w: %w", records.ErrInvalidKey, err))
	}
	ms = slices.DeleteFunc(ms, func(m member) bool { return m.key == s.key })
	o.Value = object(ms, s.escape)
	return o, nil
}

// value gives the object o of the file; in a map with a key member, the member name is put into it.
func (s *store) value(o records.Record) records.Record {
	if s.isMap() && s.key != "" {
		if ms, err := members(o.Value); err == nil {
			name, _ := marshal(o.Key, false)
			o.Value = object(setMember(ms, s.key, name, true), false)
		}
	}
	return o
}

// load reads the objects of the committed file.
func (s *store) load() ([]records.Record, error) {
	data, err := s.files.ReadFile(s.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.decode(data)
}

/*
rewrite reads the file under its lock, lets change edit its objects, and writes the file again;
an error of change leaves the file as it was.
*/
func (s *store) rewrite(change func([]records.Record) ([]records.Record, error)) error {
	f, err := s.files.OpenFile(s.file, files.O_RDWR|files.O_CREATE, s.perm)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	var objs []records.Record
	if err == nil {
		objs, err = s.decode(data)
	}
	if err == nil {
		objs, err = change(objs)
	}
	var out []byte
	if err == nil {
		out, err = s.encode(objs, data)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = f.Write(out)
	}
	if err != nil {
		// A failed seek makes Close commit nothing.
		f.Seek(-1, io.SeekStart)
		f.Close()
		return err
	}
	return f.Close()
}

// decode reads the objects of the file content data.
func (s *store) decode(data []byte) ([]records.Record, error) {
	if s.layout.Format == JSONL {
		return s.decodeLines(data)
	}
	container := data
	if s.layout.Member != "" && len(bytes.TrimSpace(data)) > 0 {
		top, err := members(data)
		if err != nil {
			return nil, s.errorf(fmt.Errorf("%w: %w", records.ErrFormat, err))
		}
		container = nil
		if i := slices.IndexFunc(top, func(m member) bool { return m.key == s.layout.Member }); i >= 0 {
			container = top[i].value
		}
	}
	if t := bytes.TrimSpace(container); len(t) == 0 || string(t) == "null" {
		return nil, nil
	}
	if s.isMap() {
		ms, err := members(container)
		if err != nil {
			return nil, s.errorf(fmt.Errorf("%w: %w", records.ErrFormat, err))
		}
		objs := make([]records.Record, 0, len(ms))
		for _, m := range ms {
			objs = append(objs, records.Record{Key: m.key, Value: m.value})
		}
		return objs, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(container, &list); err != nil {
		return nil, s.errorf(fmt.Errorf("%w: %w", records.ErrFormat, err))
	}
	objs := make([]records.Record, 0, len(list))
	seen := map[string]bool{}
	for n, raw := range list {
		o, err := s.decodeObject(raw)
		if err != nil {
			return nil, s.errorf(fmt.Errorf("object %d: %w", n, err))
		}
		if o.Key != "" && seen[o.Key] {
			return nil, s.errorf(fmt.Errorf("object %d: key %q repeated", n, o.Key))
		}
		seen[o.Key] = true
		objs = append(objs, o)
	}
	return objs, nil
}

// decodeLines reads the objects of a JSONL file, ignoring a last line without a newline.
func (s *store) decodeLines(data []byte) ([]records.Record, error) {
	var objs []records.Record
	at := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(data[:bytes.LastIndexByte(data, '\n')+1]))
	sc.Buffer(nil, len(data)+1)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		o, err := s.decodeObject(slices.Clone(line))
		if err != nil {
			return nil, s.errorf(fmt.Errorf("line %d: %w", n, err))
		}
		if i, ok := at[o.Key]; ok && o.Key != "" {
			objs[i] = o
			continue
		}
		at[o.Key] = len(objs)
		objs = append(objs, o)
	}
	return objs, sc.Err()
}

// decodeObject reads one object of an array or a line, with its key when the collection has one.
func (s *store) decodeObject(raw json.RawMessage) (records.Record, error) {
	if !json.Valid(raw) {
		return records.Record{}, fmt.Errorf("%w: not JSON", records.ErrFormat)
	}
	if s.key == "" {
		return records.Record{Value: raw}, nil
	}
	key, err := records.Key(raw, s.key)
	return records.Record{Key: key, Value: raw}, err
}

// encode writes objs in the layout of the collection, keeping the other members of the top
// object of the old file content data when the container is under a member.
func (s *store) encode(objs []records.Record, data []byte) ([]byte, error) {
	var b bytes.Buffer
	if s.layout.Format == JSONL {
		for _, o := range objs {
			if err := json.Compact(&b, o.Value); err != nil {
				return nil, err
			}
			b.WriteByte('\n')
		}
		return b.Bytes(), nil
	}
	var container json.RawMessage
	if s.isMap() {
		ms := make([]member, 0, len(objs))
		for _, o := range objs {
			ms = append(ms, member{key: o.Key, value: o.Value})
		}
		container = object(ms, s.escape)
	} else {
		raws := make([][]byte, 0, len(objs))
		for _, o := range objs {
			raws = append(raws, o.Value)
		}
		container = slices.Concat([]byte("["), bytes.Join(raws, []byte(",")), []byte("]"))
	}
	if s.layout.Member != "" {
		var top []member
		if len(bytes.TrimSpace(data)) > 0 {
			var err error
			if top, err = members(data); err != nil {
				return nil, s.errorf(fmt.Errorf("%w: %w", records.ErrFormat, err))
			}
		}
		container = object(setMember(top, s.layout.Member, container, false), s.escape)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, container); err != nil {
		return nil, err
	}
	if err := json.Indent(&b, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// errorf wraps err with the file name.
func (s *store) errorf(err error) error {
	return fmt.Errorf("recordfs: %s: %w", s.file, err)
}

// index gives the position of the object with the key in objs, or -1.
func index(objs []records.Record, key string) int {
	return slices.IndexFunc(objs, func(o records.Record) bool { return o.Key == key })
}

// member is one member of a JSON object.
type member struct {
	key   string
	value json.RawMessage
}

// members gives the members of the JSON object raw in their order.
func members(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var ms []member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var m member
		m.key, _ = tok.(string)
		if err := dec.Decode(&m.value); err != nil {
			return nil, err
		}
		ms = append(ms, m)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return ms, nil
}

// setMember sets the member key of ms to value, adding it first or last when it is missing.
func setMember(ms []member, key string, value json.RawMessage, first bool) []member {
	if i := slices.IndexFunc(ms, func(m member) bool { return m.key == key }); i >= 0 {
		ms[i].value = value
		return ms
	}
	if first {
		return slices.Insert(ms, 0, member{key: key, value: value})
	}
	return append(ms, member{key: key, value: value})
}

// object encodes ms as a JSON object, escaping HTML characters in the names when escape is set.
func object(ms []member, escape bool) json.RawMessage {
	b := []byte{'{'}
	for i, m := range ms {
		if i > 0 {
			b = append(b, ',')
		}
		key, _ := marshal(m.key, escape)
		b = append(append(append(b, key...), ':'), m.value...)
	}
	return append(b, '}')
}

// marshal encodes v as JSON, writing &, < and > in strings as \u escapes when escape is set.
func marshal(v any, escape bool) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escape)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
