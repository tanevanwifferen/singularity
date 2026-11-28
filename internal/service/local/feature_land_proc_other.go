//go:build !unix

package local

import "os/exec"

// inGroup does nothing where there are no process groups.
func inGroup(*exec.Cmd) {}
