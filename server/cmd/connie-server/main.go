package main

import (
	"os"

	"connie/server/internal/app"
)

func main() {
	os.Exit(app.Run(os.Args[1:]))
}
