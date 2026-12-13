package main

import (
	"flag"
	"fmt"
	"os"

	api "github.com/AsterLabsHQ/aster-server/internal/server"
)

func main() {
	output := flag.String("out", "", "output Markdown path, or stdout when omitted")
	flag.Parse()
	doc := api.AuthorizationDocument()
	if *output == "" {
		fmt.Print(doc)
		return
	}
	if err := os.WriteFile(*output, []byte(doc), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
