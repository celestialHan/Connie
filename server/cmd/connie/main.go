package main

import (
	"os"

	"connie/server/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}
