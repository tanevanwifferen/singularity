// Command fakebd is the stateful fake bd of package beadstest as a small
// binary of its own. NewStateful builds it once per test process, without
// -race, so that a bd call does not start the whole test binary again.
package main

import (
	"fmt"
	"os"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

func main() {
	beadstest.ServeStateful()
	fmt.Fprintln(os.Stderr, "fakebd: started without the state dir of a stateful fake bd")
	os.Exit(2)
}
