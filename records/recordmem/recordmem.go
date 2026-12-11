/*
Package recordmem is the records driver that keeps collections in memory. A collection keeps the
JSON of its objects in the order they were added. Each opened collection reads keys through its
own key member. Put replaces an object in place or adds it at the end, and Append fails with
ErrExists for a key the collection has already.
*/
package recordmem

import (
	"fmt"
	"slices"
	"sync"

	"github.com/skoszewski/simple-storage/records"
)

type driver struct {
	mu          sync.Mutex
	collections map[string]*[]records.Record
}

// New gives an empty driver.
func New() records.Driver {
	return &driver{collections: map[string]*[]records.Record{}}
}

// Collection gives the collection name, created empty when it is new.
func (d *driver) Collection(name, key string) (records.Store, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	objs, ok := d.collections[name]
	if !ok {
		objs = &[]records.Record{}
		d.collections[name] = objs
	}
	return &store{d: d, name: name, key: key, objs: objs}, nil
}

// Close does nothing; the collections stay.
func (d *driver) Close() error { return nil }

// store is one opened collection, keyed by its own key member.
type store struct {
	d    *driver
	name string
	key  string
	objs *[]records.Record
}

func (s *store) List() ([]records.Record, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	list := make([]records.Record, 0, len(*s.objs))
	for _, o := range *s.objs {
		o, err := s.out(o)
		if err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, nil
}

func (s *store) At(i int) (records.Record, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	if i < 0 || i >= len(*s.objs) {
		return records.Record{}, s.errorf(fmt.Errorf("position %d: %w", i, records.ErrNotFound))
	}
	return s.out((*s.objs)[i])
}

func (s *store) Get(key string) (records.Record, error) {
	if s.key == "" {
		return records.Record{}, s.errorf(records.ErrNoKey)
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	i, err := s.index(key)
	if err != nil {
		return records.Record{}, err
	}
	if i < 0 {
		return records.Record{}, s.errorf(fmt.Errorf("%q: %w", key, records.ErrNotFound))
	}
	return s.out((*s.objs)[i])
}

func (s *store) Put(o records.Record) error {
	if s.key == "" || o.Key == "" {
		return s.errorf(records.ErrNoKey)
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	i, err := s.index(o.Key)
	if err != nil {
		return err
	}
	o = records.Record{Value: slices.Clone(o.Value)}
	if i >= 0 {
		(*s.objs)[i] = o
		return nil
	}
	*s.objs = append(*s.objs, o)
	return nil
}

func (s *store) Delete(key string) error {
	if s.key == "" {
		return s.errorf(records.ErrNoKey)
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	i, err := s.index(key)
	if err != nil {
		return err
	}
	if i < 0 {
		return s.errorf(fmt.Errorf("%q: %w", key, records.ErrNotFound))
	}
	*s.objs = slices.Delete(*s.objs, i, i+1)
	return nil
}

func (s *store) Append(objs ...records.Record) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	added := make([]records.Record, 0, len(objs))
	for n, o := range objs {
		if o.Key != "" {
			i, err := s.index(o.Key)
			if err != nil {
				return err
			}
			if i >= 0 || slices.ContainsFunc(objs[:n], func(p records.Record) bool { return p.Key == o.Key }) {
				return s.errorf(fmt.Errorf("%q: %w", o.Key, records.ErrExists))
			}
		}
		added = append(added, records.Record{Value: slices.Clone(o.Value)})
	}
	*s.objs = append(*s.objs, added...)
	return nil
}

// index gives the position of the object with the key, or -1.
func (s *store) index(key string) (int, error) {
	for i, o := range *s.objs {
		k, err := records.Key(o.Value, s.key)
		if err != nil {
			return 0, s.errorf(fmt.Errorf("object %d: %w", i, err))
		}
		if k == key {
			return i, nil
		}
	}
	return -1, nil
}

// out gives a copy of o with its key under the key member of s.
func (s *store) out(o records.Record) (records.Record, error) {
	o.Value = slices.Clone(o.Value)
	if s.key == "" {
		return o, nil
	}
	k, err := records.Key(o.Value, s.key)
	if err != nil {
		return records.Record{}, s.errorf(err)
	}
	o.Key = k
	return o, nil
}

// errorf wraps err with the collection name.
func (s *store) errorf(err error) error {
	return fmt.Errorf("recordmem: %s: %w", s.name, err)
}
