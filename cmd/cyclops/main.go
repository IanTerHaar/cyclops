// Command cyclops restarts Docker containers on cron schedules.
package main

import (
	"fmt"
	"os"

	"github.com/IanTerHaar/cyclops/internal/config"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cyclops:", err)
		os.Exit(1)
	}
	fmt.Printf("cyclops: listening on %s (not implemented yet)\n", cfg.Addr)
}
