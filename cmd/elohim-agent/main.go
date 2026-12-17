// Command elohim-agent runs on each managed machine and serves the hub.
// This is a scaffold; it only reports its version.
package main

import (
	"fmt"

	"elohim/internal/shared/version"
)

func main() {
	fmt.Println("elohim-agent", version.String())
}
