package recordmem_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/skoszewski/simple-storage/records"
	"github.com/skoszewski/simple-storage/records/recordmem"
)

type item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type counter struct {
	Number int `json:"number"`
}

func open[T any](t *testing.T, d records.Driver, name string, key string) *records.Collection[T] {
	t.Helper()
	c, err := records.Open[T](d, name, records.Options{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wantList[T any](t *testing.T, c *records.Collection[T], want string) {
	t.Helper()
	list, err := c.List()
	if err != nil || fmt.Sprint(list) != want {
		t.Fatalf("List = %v, %v, want %s", list, err, want)
	}
}

func TestKeyed(t *testing.T) {
	d := recordmem.New()
	c := open[item](t, d, "items", "id")
	wantList(t, c, "[]")
	if err := c.Append(item{"0A", "web"}, item{"0B", "mail"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Append(item{"0A", "again"}); !errors.Is(err, records.ErrExists) {
		t.Fatalf("Append of an existing key: %v", err)
	}
	if err := c.Append(item{"0C", "x"}, item{"0C", "y"}); !errors.Is(err, records.ErrExists) {
		t.Fatalf("Append of a key twice: %v", err)
	}
	if err := c.Put(item{"0A", "www"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(item{"0C", "vpn"}); err != nil {
		t.Fatal(err)
	}
	wantList(t, c, "[{0A www} {0B mail} {0C vpn}]")
	if v, err := c.Get("0B"); err != nil || v.Name != "mail" {
		t.Fatalf("Get(0B) = %v, %v", v, err)
	}
	if v, err := c.At(2); err != nil || v.ID != "0C" {
		t.Fatalf("At(2) = %v, %v", v, err)
	}
	if _, err := c.At(3); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("At(3): %v", err)
	}
	if err := c.Delete("0B"); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete("0B"); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("second Delete(0B): %v", err)
	}
	if _, err := c.Get("0B"); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("Get(0B) after Delete: %v", err)
	}
	if err := c.Put(item{Name: "no id"}); !errors.Is(err, records.ErrInvalidKey) {
		t.Fatalf("Put without a key value: %v", err)
	}
	again := open[item](t, d, "items", "id")
	wantList(t, again, "[{0A www} {0C vpn}]")
	other := open[item](t, d, "other", "id")
	wantList(t, other, "[]")
}

func TestUnkeyed(t *testing.T) {
	d := recordmem.New()
	c := open[item](t, d, "log", "")
	if err := c.Append(item{"0A", "x"}, item{"0A", "y"}); err != nil {
		t.Fatal(err)
	}
	wantList(t, c, "[{0A x} {0A y}]")
	if _, err := c.Get("0A"); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Get without a key: %v", err)
	}
	if err := c.Put(item{"0A", "z"}); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Put without a key: %v", err)
	}
	if err := c.Delete("0A"); !errors.Is(err, records.ErrNoKey) {
		t.Fatalf("Delete without a key: %v", err)
	}
	keyed := open[item](t, d, "log", "id")
	if v, err := keyed.Get("0A"); err != nil || v.Name != "x" {
		t.Fatalf("Get through a keyed handle = %v, %v", v, err)
	}
	bad := open[item](t, d, "log", "missing")
	if _, err := bad.List(); !errors.Is(err, records.ErrInvalidKey) {
		t.Fatalf("List with a key member the objects lack: %v", err)
	}
}

func TestNumericKeys(t *testing.T) {
	c := open[counter](t, recordmem.New(), "counters", "number")
	for n := 1; n <= 3; n++ {
		if err := c.Put(counter{n}); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := c.Get("2"); err != nil || v.Number != 2 {
		t.Fatalf("Get(2) = %v, %v", v, err)
	}
}

func TestConcurrentPuts(t *testing.T) {
	c := open[item](t, recordmem.New(), "items", "id")
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 25 {
				if err := c.Put(item{ID: fmt.Sprintf("g%d-%d", g, i)}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if list, err := c.List(); err != nil || len(list) != 200 {
		t.Fatalf("List after concurrent Puts has %d objects, %v, want 200", len(list), err)
	}
}
