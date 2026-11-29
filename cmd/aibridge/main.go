package main

import (
	"github.com/SeltikHD/aibridge/internal/cli"
	"os"
)

var version = "dev"
var commit = "unknown"
var date = "unknown"

func main() { os.Exit(cli.Run(os.Args[1:], version, commit, date)) }
