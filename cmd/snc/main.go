package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"snx/internal/snc"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := snc.Run(ctx, os.Args[1:], os.Getenv("SNX_URL"), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
