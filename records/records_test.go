package records_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/skoszewski/simple-storage/records"
)

// memory is a records driver whose one collection keeps its objects in a slice.
type memory struct {
	key  string
	objs []records.Record
}

func (m *memory) Collection(name, key string) (records.Store, error) {
	m.key = key
	return m, nil
}
func (m *memory) Close() error                    { return nil }
func (m *memory) List() ([]records.Record, error) { return m.objs, nil }
func (m *memory) At(i int) (records.Record, error) {
	if i < 0 || i >= len(m.objs) {
		return records.Record{}, records.ErrNotFound
	}
	return m.objs[i], nil
}
func (m *memory) Get(key string) (records.Record, error) {
	for _, o := range m.objs {
		if o.Key == key {
			return o, nil
		}
	}
	return records.Record{}, records.ErrNotFound
}
func (m *memory) Put(o records.Record) error          { m.objs = append(m.objs, o); return nil }
func (m *memory) Delete(key string) error             { return nil }
func (m *memory) Append(objs ...records.Record) error { m.objs = append(m.objs, objs...); return nil }

type item struct {
	ID   any    `json:"id"`
	Note string `json:"note"`
}

func TestKeys(t *testing.T) {
	d := &memory{}
	c, err := records.Open[item](d, "items", records.Options{Key: "id"})
	if err != nil || d.key != "id" {
		t.Fatalf("Open: %v, key %q", err, d.key)
	}
	if err := c.Append(item{ID: "a", Note: "x&y"}, item{ID: 7}, item{ID: 1.5}); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, o := range d.objs {
		keys = append(keys, o.Key)
	}
	if fmt.Sprint(keys) != "[a 7 1.5]" || string(d.objs[0].Value) != `{"id":"a","note":"x&y"}` {
		t.Fatalf("objects %q, first %s", keys, d.objs[0].Value)
	}
	for _, id := range []any{nil, "", true, []int{1}} {
		if err := c.Put(item{ID: id}); !errors.Is(err, records.ErrInvalidKey) {
			t.Fatalf("Put with id %v: %v", id, err)
		}
	}
	if v, err := c.Get("7"); err != nil || v.ID != float64(7) {
		t.Fatalf("Get(7) = %v, %v", v, err)
	}
	if v, err := c.At(0); err != nil || v.Note != "x&y" {
		t.Fatalf("At(0) = %v, %v", v, err)
	}
	if _, err := c.At(9); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("At(9): %v", err)
	}
	none, _ := records.Open[item](&memory{}, "items", records.Options{})
	if err := none.Append(item{}); err != nil {
		t.Fatalf("Append without a key: %v", err)
	}
}
