/*
Package records defines collections of objects of a caller's type T. A collection is opened by
name on a records driver with Open; the driver decides where and how the collection is kept.

Every collection is indexed by position, the order the driver keeps: List gives all objects and At
one of them. With Options.Key it is also indexed by key, the value of the member Key of each
object, a string or a number: Get reads an object, Put replaces the object with the same key where
it is or adds it at the end, and Delete removes it. Append adds objects at the end. Calls by key on
a collection without a key fail with ErrNoKey.

A driver implements Driver, which opens a Store by collection name. A Store holds the objects as
Record values, the JSON of each object with its key; Key gives the key of a JSON object.
*/
package records

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	// ErrNotFound is the error of a key or position that has no object.
	ErrNotFound = errors.New("records: not found")
	// ErrExists is the error of Append for a key the collection has already.
	ErrExists = errors.New("records: key exists")
	// ErrNoKey is the error of a call by key on a collection that has no key.
	ErrNoKey = errors.New("records: the collection has no key")
	// ErrInvalidKey is the error of an object whose key member is missing, empty or not a string or a number.
	ErrInvalidKey = errors.New("records: invalid key")
	// ErrFormat is the error of options a driver cannot keep, or of stored data that does not fit them.
	ErrFormat = errors.New("records: wrong format")
)

// Options configure a collection.
type Options struct {
	// Key names the member of the objects that holds their key; empty means no key.
	Key string
}

// Driver is a records driver: it opens the collections it keeps by name.
type Driver interface {
	// Collection gives the collection name, whose objects hold their key in member key, or
	// have no key when key is empty.
	Collection(name, key string) (Store, error)
	// Close releases the driver.
	Close() error
}

/*
Store is one collection of a records driver, holding objects as JSON. Positions count from
0 in the order of the collection. Put replaces the object with the key of o where it is, or adds
o at the end; Append adds objects at the end and fails with ErrExists for a key the collection
has already, unless the driver keeps a log in which a later object replaces an earlier one.
*/
type Store interface {
	List() ([]Record, error)
	At(i int) (Record, error)
	Get(key string) (Record, error)
	Put(o Record) error
	Delete(key string) error
	Append(objs ...Record) error
}

// Record is one object of a collection, as a records driver keeps it.
type Record struct {
	// Key is the key of the object, empty when the collection has none.
	Key string
	// Value is the JSON object, with its key member.
	Value json.RawMessage
}

// Collection is a collection of objects of type T.
type Collection[T any] struct {
	store Store
	name  string
	key   string
}

// Open gives the collection name of the records driver d.
func Open[T any](d Driver, name string, opts Options) (*Collection[T], error) {
	s, err := d.Collection(name, opts.Key)
	if err != nil {
		return nil, err
	}
	return &Collection[T]{store: s, name: name, key: opts.Key}, nil
}

// List gives every object in the order of the collection.
func (c *Collection[T]) List() ([]T, error) {
	objs, err := c.store.List()
	if err != nil {
		return nil, err
	}
	list := make([]T, 0, len(objs))
	for _, o := range objs {
		v, err := c.value(o)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, nil
}

// At gives the object at position i, counted from 0.
func (c *Collection[T]) At(i int) (T, error) {
	o, err := c.store.At(i)
	if err != nil {
		var zero T
		return zero, err
	}
	return c.value(o)
}

// Get gives the object with the key.
func (c *Collection[T]) Get(key string) (T, error) {
	o, err := c.store.Get(key)
	if err != nil {
		var zero T
		return zero, err
	}
	return c.value(o)
}

// Put replaces the object with the key of v where it is, or adds v at the end.
func (c *Collection[T]) Put(v T) error {
	o, err := c.object(v)
	if err != nil {
		return err
	}
	return c.store.Put(o)
}

// Delete removes the object with the key.
func (c *Collection[T]) Delete(key string) error {
	return c.store.Delete(key)
}

// Append adds the objects vs at the end.
func (c *Collection[T]) Append(vs ...T) error {
	objs := make([]Record, 0, len(vs))
	for _, v := range vs {
		o, err := c.object(v)
		if err != nil {
			return err
		}
		objs = append(objs, o)
	}
	return c.store.Append(objs...)
}

// object encodes v, with its key when the collection has one.
func (c *Collection[T]) object(v T) (Record, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return Record{}, fmt.Errorf("records: collection %s: %w", c.name, err)
	}
	o := Record{Value: bytes.TrimSuffix(b.Bytes(), []byte("\n"))}
	if c.key == "" {
		return o, nil
	}
	key, err := Key(o.Value, c.key)
	if err != nil {
		return Record{}, fmt.Errorf("records: collection %s: %w", c.name, err)
	}
	o.Key = key
	return o, nil
}

// value decodes the object o.
func (c *Collection[T]) value(o Record) (T, error) {
	var v T
	if err := json.Unmarshal(o.Value, &v); err != nil {
		return v, fmt.Errorf("records: collection %s: %w", c.name, err)
	}
	return v, nil
}

// Key gives the key that the member key of the JSON object value holds: a non-empty string, or
// the text of a number.
func Key(value json.RawMessage, key string) (string, error) {
	var ms map[string]json.RawMessage
	if err := json.Unmarshal(value, &ms); err != nil || ms == nil {
		return "", fmt.Errorf("%w: not a JSON object", ErrInvalidKey)
	}
	m, ok := ms[key]
	if !ok {
		return "", fmt.Errorf("%w: no member %q", ErrInvalidKey, key)
	}
	var s string
	if json.Unmarshal(m, &s) == nil && s != "" {
		return s, nil
	}
	var n json.Number
	if json.Unmarshal(m, &n) == nil && n != "" {
		return n.String(), nil
	}
	return "", fmt.Errorf("%w: member %q is %s", ErrInvalidKey, key, m)
}
