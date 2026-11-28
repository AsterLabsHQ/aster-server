package main

import (
	"log"
	"os"

	"entgo.io/ent/entc"
	"entgo.io/ent/entc/gen"
)

func main() {
	// The generator's dependencies are isolated from the backend runtime.
	// Load the schema from its owning module.
	if err := os.Chdir("../.."); err != nil {
		log.Fatal(err)
	}
	storage, err := gen.NewStorage("sql")
	if err != nil {
		log.Fatal(err)
	}
	runtimeStorage := *storage
	runtimeStorage.SchemaMode &^= gen.Migrate
	config := &gen.Config{
		Storage:  &runtimeStorage,
		Features: []gen.Feature{gen.FeatureUpsert},
	}
	if err := entc.Generate("./schema", config); err != nil {
		log.Fatal(err)
	}
}
