package records_test

import (
	"fmt"
	"log"

	"github.com/skoszewski/simple-storage/records"
	"github.com/skoszewski/simple-storage/records/recordmem"
)

type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func ExampleOpen() {
	items, err := records.Open[Item](recordmem.New(), "items", records.Options{Key: "id"})
	if err != nil {
		log.Fatal(err)
	}
	if err := items.Append(Item{"0A", "one"}, Item{"0B", "two"}); err != nil {
		log.Fatal(err)
	}
	if err := items.Put(Item{"0A", "first"}); err != nil {
		log.Fatal(err)
	}
	if err := items.Delete("0B"); err != nil {
		log.Fatal(err)
	}
	if err := items.Put(Item{"0C", "three"}); err != nil {
		log.Fatal(err)
	}

	c, _ := items.Get("0C")
	first, _ := items.At(0)
	all, _ := items.List()
	fmt.Println(c.Name, first.Name, all)
	// Output: three first [{0A first} {0C three}]
}
