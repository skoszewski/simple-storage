# simple-storage

A Go module for keeping files and records with copy-on-write, an optional backup and one writer per
file. It has two storage types, each a package that defines its interface, with its drivers in
the packages beneath it.

- **Files**: an API that follows the `os` package, with copy-on-write, a single backup, lock
  files and appends that readers see once committed.
- **Records**: collections of objects of a caller's Go type, opened by name, with keys and
  positions.

Requires Go 1.27.

```sh
go get github.com/skoszewski/simple-storage
```

## Packages

| Package | Content |
|---|---|
| `storage` | The error and the lock timeout shared by the storage types |
| `files` | The file API: `Files`, `File`, `Options`, `O_BACKUP` |
| `files/localfs` | Files in a directory of the local file system |
| `files/memfs` | Files in memory |
| `records` | The records API: `Collection[T]`, `Open`, `Driver`, `Store` |
| `records/recordfs` | Collections in JSON or JSONL files of a files store |
| `records/recordmem` | Collections in memory |

The documentation of each package describes its API and behaviour, with runnable examples. Read it
locally with `go doc`:

```sh
go doc -all github.com/skoszewski/simple-storage/records/recordfs
```

## Example

```go
type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

fsys, err := localfs.Open("/var/lib/app", files.Options{})
db, err := recordfs.Open(fsys, recordfs.Options{
	Name:    "{name}-data.json",
	Layouts: map[string]recordfs.Layout{"items": {Member: "items"}},
})
items, err := records.Open[Item](db, "items", records.Options{Key: "id"})
err = items.Put(Item{ID: "0A", Name: "first"})
```

## Notice

This package has been designed and coded with the help of AI.
