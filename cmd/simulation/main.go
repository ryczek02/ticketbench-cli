// Command simulation seeds PostgreSQL, MariaDB, MongoDB and Valkey with the
// same ticket dataset and lets a crowd of virtual users loose on all four at
// once, with a live dashboard in the terminal.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/ryczek02/ticketbench-cli/internal/simcmd"
)

func main() {
	// In the dashboard the terminal is in raw mode and Ctrl-C arrives as a
	// key; in headless mode it is a signal. Both stop the users gracefully.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := simcmd.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
