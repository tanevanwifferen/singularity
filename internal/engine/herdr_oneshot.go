package engine

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// herdrOneshotTimeoutMS bounds the single turn a `herdr-oneshot` invocation
// runs. Short on purpose: a one-shot call is a classifier prompt or a
// commit-message/MR-title draft, never a real coding turn, so it should fail
// fast rather than sit on herdrDefaultTurnTimeout's 30 minutes.
const herdrOneshotTimeoutMS = 2 * 60 * 1000

// RunHerdrOneshot implements `singularity herdr-oneshot <prompt>`, the
// herdr backend's OneShotCommand. It runs the driver for one turn and reads
// its markers with the backend's own parser.
//
// oneshot.Run SIGKILLs this process at its timeout. The driver then cannot
// write its next line and removes its terminal; the reaper covers the rest.
func RunHerdrOneshot(args []string) int {
	fs := flag.NewFlagSet("herdr-oneshot", flag.ContinueOnError)
	timeoutMS := fs.Int("timeout-ms", herdrOneshotTimeoutMS, "bound on the single turn this runs")
	hcBin := fs.String("hc", "", "herdr core binary (as herdr-driver's --hc)")
	labels := herdrLabelFlag{}
	fs.Var(labels, "label", "extra terminal label, key=value (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	prompt := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(prompt) == "" {
		fmt.Fprintln(os.Stderr, "herdr-oneshot: a prompt is required")
		return 2
	}

	answer, err := runHerdrOneshot(prompt, time.Duration(*timeoutMS)*time.Millisecond, *hcBin, labels)
	if err != nil {
		fmt.Fprintf(os.Stderr, "herdr-oneshot: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stdout, answer)
	return 0
}

func runHerdrOneshot(prompt string, timeout time.Duration, hcBin string, labels map[string]string) (string, error) {
	name := "singl-1s-" + randomHex(6)
	sessionID := newSessionUUID()
	model := Models().ClassifierModel("claude")

	if labels[herdrLabelAgent] == "" {
		labels[herdrLabelAgent] = "oneshot"
	}
	claudeArgs := []string{"--permission-mode", "bypassPermissions", "--session-id", sessionID}
	if model != "" {
		claudeArgs = append(claudeArgs, "--model", model)
	}
	driverArgs := herdrDriverArgs(name, sessionID, timeout, labels, nil, claudeArgs)
	if hcBin != "" {
		// Driver flags go before the `--` that starts claude's.
		driverArgs = append([]string{driverArgs[0], "--hc", hcBin}, driverArgs[1:]...)
	}

	binary := (&herdrBackend{}).Binary()
	cmd := exec.Command(binary, driverArgs...)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("driver stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("driver stdout pipe: %w", err)
	}
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start driver: %w", err)
	}

	// One task, then EOF: relay's queue runs it and returns once stdin
	// closes and the turn is done (see herdr_driver.go's relay), which is
	// exactly "one prompt in, one answer out, then exit".
	if _, err := stdin.Write(herdrTaskLine(prompt)); err != nil {
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("write prompt: %w", err)
	}
	if err := stdin.Close(); err != nil {
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("close driver stdin: %w", err)
	}

	answer, resultErr := collectHerdrOneshotAnswer(stdout)
	// After a failed read the driver may still be writing: with the pipe
	// closed it gets an error, and ends, instead of blocking cmd.Wait.
	_ = stdout.Close()

	waitErr := cmd.Wait()
	if resultErr != nil {
		return "", resultErr
	}
	if waitErr != nil {
		return "", fmt.Errorf("driver exited: %w", waitErr)
	}
	if strings.TrimSpace(answer) == "" {
		return "", fmt.Errorf("driver produced no text for this turn")
	}
	return answer, nil
}

// collectHerdrOneshotAnswer decodes the driver's marker-protocol stdout with
// the same parseLine herdrBackend.ParseEvent uses for real sessions,
// collecting BackendText content until the turn's BackendResult settles it.
// A zero-value herdrBackend is enough: parseLine's only receiver state is
// initOnce/sessionID/launchModel, all irrelevant to a one-shot caller that
// throws the session-init event away.
func collectHerdrOneshotAnswer(r io.Reader) (string, error) {
	b := &herdrBackend{}
	var lines []string
	var resultErr error
	// It reads to the end even after a failed result: a driver blocked on a
	// full pipe never exits.
	readErr := readLines(r, func(line []byte) {
		for _, ev := range b.parseLine(string(line)) {
			switch ev.Kind {
			case BackendText:
				lines = append(lines, ev.Content)
			case BackendResult:
				if ev.IsResultError && resultErr == nil {
					resultErr = errors.New(ev.Content)
				}
			case BackendError:
				// Driver-level warnings are not fatal on their own — the
				// transcript text collected so far still stands.
			}
		}
	}, func(size int64) {
		fmt.Fprintf(os.Stderr, "herdr-oneshot: %s\n", oversizedEventNote(size))
	})
	if resultErr != nil {
		return "", resultErr
	}
	if readErr != nil {
		return "", fmt.Errorf("read driver output: %w", readErr)
	}
	return strings.Join(lines, "\n"), nil
}
