package recordfs_test

import (
	"fmt"
	"log"

	"github.com/skoszewski/simple-storage/files"
	"github.com/skoszewski/simple-storage/files/memfs"
	"github.com/skoszewski/simple-storage/records"
	"github.com/skoszewski/simple-storage/records/recordfs"
)

func ExampleOpen() {
	fsys := memfs.New(files.Options{})
	db, err := recordfs.Open(fsys, recordfs.Options{
		Name: "{name}-data.json",
		Layouts: map[string]recordfs.Layout{
			"items": {Member: "items"},
			"users": {Member: "users", Container: recordfs.Map},
		},
	})
	if err != nil {
		log.Fatal(err)
	}

	type Item struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type User struct {
		Name  string   `json:"name"`
		Roles []string `json:"roles"`
	}
	items, err := records.Open[Item](db, "items", records.Options{Key: "id"})
	if err != nil {
		log.Fatal(err)
	}
	users, err := records.Open[User](db, "users", records.Options{Key: "name"})
	if err != nil {
		log.Fatal(err)
	}
	if err := items.Put(Item{"0A", "first"}); err != nil {
		log.Fatal(err)
	}
	if err := users.Put(User{"u01", []string{"read"}}); err != nil {
		log.Fatal(err)
	}

	for _, name := range []string{"items-data.json", "users-data.json"} {
		data, _ := fsys.ReadFile(name)
		fmt.Print(string(data))
	}
	u, _ := users.Get("u01")
	fmt.Println(u.Name, u.Roles)
	// Output:
	// {
	//   "items": [
	//     {
	//       "id": "0A",
	//       "name": "first"
	//     }
	//   ]
	// }
	// {
	//   "users": {
	//     "u01": {
	//       "roles": [
	//         "read"
	//       ]
	//     }
	//   }
	// }
	// u01 [read]
}
