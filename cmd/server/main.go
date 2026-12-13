package main

import "os"

func main() {
	runner := wireCLI(os.Stderr, wireApp)
	os.Exit(runner.Run(os.Args[1:]))
}
