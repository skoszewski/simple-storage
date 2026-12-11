package localfs_test

import (
	"fmt"
	"log"
	"os"

	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/files/localfs"
)

func ExampleOpen() {
	dir, err := os.MkdirTemp("", "localfs")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	fsys, err := localfs.Open(dir, files.Options{})
	if err != nil {
		log.Fatal(err)
	}
	defer fsys.Close()

	if err := fsys.WriteFile("settings.conf", []byte("v1\n"), 0o644); err != nil {
		log.Fatal(err)
	}
	f, err := fsys.OpenFile("settings.conf", files.O_WRONLY|files.O_TRUNC|files.O_BACKUP, 0)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := f.Write([]byte("v2\n")); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}

	data, _ := fsys.ReadFile("settings.conf")
	bak, _ := fsys.ReadFile("settings.conf.bak")
	fmt.Printf("settings.conf: %ssettings.conf.bak: %s", data, bak)
	// Output:
	// settings.conf: v2
	// settings.conf.bak: v1
}
