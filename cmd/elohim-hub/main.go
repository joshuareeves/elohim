// Command elohim-hub is the central Elohim server: API, web UI, storage and
// the agent manager. This is a scaffold; it only reports its version.
package main

import (
	"fmt"

	"elohim/internal/shared/version"
)

func main() {
	fmt.Println("elohim-hub", version.String())
}
