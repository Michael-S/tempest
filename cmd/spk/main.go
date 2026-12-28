// Command spk is Tempest's package-authoring CLI: local keyring management,
// package definition creation, packing (which signs), verification, unpacking,
// local dev proxy, app-index publish and app-index query.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runContext(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
