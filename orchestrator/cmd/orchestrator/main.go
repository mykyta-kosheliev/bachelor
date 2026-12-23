package main

import (
	"os"

	"orchestrator/cli"
)

func main() {
	os.Exit(cli.Execute())
}
