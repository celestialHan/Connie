package main

import (
	"os"

	"connie/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}
