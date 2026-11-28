package beadstest

// The stateful fake bd as its own binary. Run as the test binary again, each
// bd call pays the start of the whole test binary (package init, and under
// -race the race runtime): about 180 ms, and a feature test makes hundreds
// of calls. The small binary of ./fakebd, built once per test process
// without -race, starts in a few milliseconds.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

const fakePackage = "gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest/fakebd"

var fakeBin struct {
	once sync.Once
	dir  string
	path string
	err  error
}

// fakeBinary is the path of the built fake bd, or an error when it cannot
// be built (no go tool, say): the test binary then serves bd itself.
func fakeBinary() (string, error) {
	fakeBin.once.Do(func() {
		goTool, err := exec.LookPath("go")
		if err != nil {
			goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
		}
		dir, err := os.MkdirTemp("", "singl-fakebd-")
		if err != nil {
			fakeBin.err = err
			return
		}
		fakeBin.dir = dir
		path := filepath.Join(dir, "bd-fake")
		out, err := exec.Command(goTool, "build", "-buildvcs=false", "-o", path, fakePackage).CombinedOutput()
		if err != nil {
			fakeBin.err = fmt.Errorf("go build %s: %v\n%s", fakePackage, err, out)
			return
		}
		fakeBin.path = path
	})
	return fakeBin.path, fakeBin.err
}

// Main is a TestMain for a package that uses NewStateful: it serves bd when
// the process was started as the fake (the fallback), runs the tests, and
// removes the built fake bd.
func Main(m *testing.M) {
	ServeStateful()
	code := m.Run()
	if fakeBin.dir != "" {
		_ = os.RemoveAll(fakeBin.dir)
	}
	os.Exit(code)
}
