package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"external-nat.clemon.icu/controller/internal/cli"
	"external-nat.clemon.icu/controller/internal/controller"
	"golang.org/x/term"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	runner := cli.Runner{ReadCleanupReviews: controller.ReadCleanupReviews}
	err := runner.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd())))
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
