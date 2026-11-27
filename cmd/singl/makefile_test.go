package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// With GOPATH not exported the install targets wrote to /bin. This is a dry
// run (make -n): nothing is built or installed.
func TestMakeInstallDefaultsGOPATH(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	var env []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GOPATH", "MAKEFLAGS", "MFLAGS", "MAKELEVEL":
		default:
			env = append(env, kv)
		}
	}
	run := func(dir string, extra []string, name string, args ...string) string {
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, append(env[:len(env):len(env)], extra...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v", name, args, err)
		}
		return string(out)
	}
	root := filepath.Join("..", "..")
	gopath := strings.TrimSpace(run(root, nil, "go", "env", "GOPATH"))
	for _, target := range []string{"install", "install-singl"} {
		for name, tc := range map[string]struct {
			env  []string
			want string
		}{
			"unset": {nil, gopath},
			"set":   {[]string{"GOPATH=/somewhere/go"}, "/somewhere/go"},
		} {
			out := run(root, tc.env, "make", "-n", target)
			for _, want := range []string{"build/singl " + tc.want + "/bin/", `singl to ` + tc.want + `/bin/"`} {
				if !strings.Contains(out, want) {
					t.Errorf("make %s with GOPATH %s lacks %q:\n%s", target, name, want, out)
				}
			}
		}
	}
}
