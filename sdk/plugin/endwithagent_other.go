//go:build !linux

package plugin

import "os/exec"

// endWithTheAgent does nothing: outside Linux, a module whose agent is killed
// without calling Kill keeps running until it's ended by hand, a known limit
// (spec m1/module-sdk).
func endWithTheAgent(*exec.Cmd) {}
