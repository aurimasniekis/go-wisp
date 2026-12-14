// Command wisp is the Wisp server. For now it only prints its version.
package main

import (
	"fmt"
	"os"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if _, err := fmt.Fprintf(os.Stdout, "wisp %s\n", version); err != nil {
		os.Exit(1)
	}
}
