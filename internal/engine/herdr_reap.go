package engine

// Labels and orphans. The driver kills and removes its terminal on every way
// out it can run code on. A driver that is SIGKILLed (or a machine that
// loses the daemon) leaves the terminal behind, with an unsupervised claude
// in it; the labels below are how such a terminal is found again.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// herdrLabelMark is on every terminal singularity creates, and is the
	// only thing the reaper selects by.
	herdrLabelMark    = "singl"
	herdrLabelAgent   = "singl.agent"
	herdrLabelDriver  = "singl.driver" // pid of the owning driver
	herdrLabelHost    = "singl.host"
	herdrLabelWorkDir = "singl.workdir"
	// herdrLabelWhere is the column `hc ls` shows to the owner.
	herdrLabelWhere = "where"
)

// herdrTerminalLabels builds a terminal's labels. extra is applied first, so
// that it cannot override what the reaper relies on.
func herdrTerminalLabels(extra map[string]string, name, cwd, host string, pid int) map[string]string {
	labels := map[string]string{}
	for k, v := range extra {
		labels[k] = v
	}
	agent := labels[herdrLabelAgent]
	if agent == "" {
		agent = name
	}
	if labels[herdrLabelWhere] == "" {
		labels[herdrLabelWhere] = fmt.Sprintf("singl %s · %s", agent, filepath.Base(cwd))
	}
	labels[herdrLabelMark] = "1"
	labels[herdrLabelDriver] = strconv.Itoa(pid)
	labels[herdrLabelHost] = host
	labels[herdrLabelWorkDir] = cwd
	return labels
}

// ReapHerdrOrphans kills and removes the terminals singularity left behind:
// those with its label whose driver process is gone. It touches nothing else
// and returns how many it removed.
func ReapHerdrOrphans(ctx context.Context) (int, error) {
	bin, err := resolveHCBinary(configuredHCBinary())
	if err != nil {
		return 0, nil // no hc, so no terminals; the preflight reports it
	}
	host, err := os.Hostname()
	if err != nil {
		return 0, fmt.Errorf("hostname: %w", err)
	}
	return hcClient{bin: bin}.reapOrphans(ctx, host, herdrDriverAlive)
}

func (c hcClient) reapOrphans(ctx context.Context, host string, alive func(pid int) bool) (int, error) {
	var list struct {
		Terminals []hcTerminal `json:"terminals"`
	}
	params := hcParams{"labels": map[string]string{herdrLabelMark: "1"}, "all": true}
	if err := c.call(ctx, "terminal.list", params, &list); err != nil {
		return 0, err
	}
	reaped := 0
	var errs []error
	for _, t := range list.Terminals {
		// Each condition is checked here as well as in the filter: killing
		// someone else's terminal is the one mistake that must not happen.
		// "machine/t7" is a terminal on another machine.
		if strings.Contains(t.Address, "/") || t.Labels[herdrLabelMark] != "1" || t.Labels[herdrLabelHost] != host {
			continue
		}
		pid, err := strconv.Atoi(t.Labels[herdrLabelDriver])
		if err != nil || pid <= 0 || alive(pid) {
			continue
		}
		if err := c.destroy(ctx, t.Address); err != nil {
			errs = append(errs, err)
			continue
		}
		reaped++
	}
	return reaped, errors.Join(errs...)
}

// destroyOwn removes the terminal this driver created but never learned the
// address of: the reaper's selection, with every other driver left alone.
func (d *herdrDriver) destroyOwn(ctx context.Context) error {
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("hostname: %w", err)
	}
	_, err = d.hc.reapOrphans(ctx, host, func(pid int) bool { return pid != os.Getpid() })
	return err
}

// destroy ends a terminal's program and removes the terminal. One that is
// already gone is success.
func (c hcClient) destroy(ctx context.Context, terminal string) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(500 * time.Millisecond):
			}
		}
		target := hcParams{"terminal": terminal}
		killErr := c.call(ctx, "terminal.kill", target, nil)
		if hcKind(killErr) == hcKindNotFound {
			return nil
		}
		rmErr := c.call(ctx, "terminal.rm", target, nil)
		if rmErr == nil || hcKind(rmErr) == hcKindNotFound {
			return nil
		}
		err = fmt.Errorf("remove terminal %s: %w", terminal, errors.Join(killErr, rmErr))
	}
	return err
}

// herdrDriverAlive reports whether pid is a running herdr driver. When the
// command line cannot be read (no /proc) or reads empty (a process in the
// middle of exec, or not yet reaped), a live pid counts as a driver: a stray
// terminal is cheaper than a killed agent.
func herdrDriverAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(cmdline) == 0 {
		return true
	}
	return strings.Contains(string(cmdline), "herdr-driver")
}
