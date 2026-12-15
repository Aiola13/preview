package main

import (
	"os"

	"preview/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
