package memfs_test

import (
	"fmt"
	"log"

	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/files/memfs"
)

func ExampleNew() {
	fsys := memfs.New(files.Options{})
	defer fsys.Close()

	if err := fsys.WriteFile("events.log", []byte("start\n"), 0o600); err != nil {
		log.Fatal(err)
	}
	f, err := fsys.OpenFile("events.log", files.O_WRONLY|files.O_APPEND, 0)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := f.Write([]byte("saved\n")); err != nil {
		log.Fatal(err)
	}
	before, _ := fsys.ReadFile("events.log")
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	after, _ := fsys.ReadFile("events.log")
	fmt.Printf("before Close:\n%safter Close:\n%s", before, after)
	// Output:
	// before Close:
	// start
	// after Close:
	// start
	// saved
}
