package main

import (
	"log"
	"os"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/config"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "owner-code" {
		os.Exit(runOwnerCode(os.Args[2:], os.Stdout, os.Stderr))
	}
	if err := config.ApplyServerDefaults(); err != nil {
		log.Fatal(err)
	}
	app.Run()
}
