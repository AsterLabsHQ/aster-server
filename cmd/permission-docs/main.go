package main

import (
	"flag"
	"fmt"
	"os"
)

type documents struct {
	Permissions string
	Routes      []byte
}

func main() {
	output := flag.String("out", "", "output Markdown path, or stdout when omitted")
	routes := flag.String("gateway-out", "", "optional generated gateway catalog path")
	flag.Parse()
	docs, err := wireDocuments()
	if err == nil && *routes != "" {
		err = os.WriteFile(*routes, docs.Routes, 0o644)
	}
	if err == nil {
		if *output == "" {
			_, err = fmt.Print(docs.Permissions)
		} else {
			err = os.WriteFile(*output, []byte(docs.Permissions), 0o644)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
