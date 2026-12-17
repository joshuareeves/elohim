// Command elohim is the user's CLI, mainly for fetching short-lived SSH
// certificates (elohim login). This is a scaffold; it only reports its version.
package main

import (
	"fmt"

	"elohim/internal/shared/version"
)

func main() {
	fmt.Println("elohim", version.String())
}
