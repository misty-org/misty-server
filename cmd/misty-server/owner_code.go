package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func runOwnerCode(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: misty-server owner-code")
		return 2
	}
	if err := config.ApplyServerDefaults(); err != nil {
		fmt.Fprintf(stderr, "load server defaults: %v\n", err)
		return 1
	}
	database := &db.Database{
		DSN: strings.TrimSpace(os.Getenv("DATABASE_URL")),
	}
	if err := database.Start(); err != nil {
		fmt.Fprintf(stderr, "connect to database: %v\n", err)
		return 1
	}
	defer database.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code, err := database.IssueServerOwnerCode(ctx, db.DefaultServerOwnerCodeTTL)
	if errors.Is(err, db.ErrServerAlreadyOwned) {
		fmt.Fprintln(stderr, "this server already has an owner")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "issue owner code: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, code)
	return 0
}
