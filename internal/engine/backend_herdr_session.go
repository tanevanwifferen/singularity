package engine

// UnattendedSessionCommand delegates to pi. The interface contract (see
// backend.go) wants one exec that runs a tool-enabled session to completion
// and takes the session with it when it dies. rebaseWithAgent (worktree.go)
// SIGKILLs that process on its timeout or on cancel and then runs
// `git rebase --abort`. An hc terminal belongs to the hc server, not to the
// process that asked for it: a killed driver would leave claude editing the
// worktree while the rebase is aborted under it, until a later reap. `hc
// exec` has no terminal, so for claude it is print mode, which the Max-plan
// auth this backend exists for refuses. pi in print mode has neither problem
// (see backend_pi_session.go).
func (b *herdrBackend) UnattendedSessionCommand(prompt string) (string, []string, error) {
	return NewPiBackend("").UnattendedSessionCommand(prompt)
}
