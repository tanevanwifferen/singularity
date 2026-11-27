package service

import "errors"

// Sentinel errors that cross the service boundary. The remote implementation
// MUST decode a server-sent error code (e.g. {"code":"MR_ALREADY_EXISTS"}) and
// return the matching sentinel here so views can rely on errors.Is.
//
// Each sentinel is wrapped, not replaced, by callers — implementations should
// use fmt.Errorf("...: %w", ErrFoo) to attach context while preserving identity.
var (
	// ErrMRAlreadyExists is returned by MRService.Create when a merge/pull
	// request already exists for the source branch. Mirrors git.ErrMRAlreadyExists.
	// Code: "MR_ALREADY_EXISTS".
	ErrMRAlreadyExists = errors.New("a merge request already exists for this branch")

	// ErrNotFound indicates the requested resource (repo, branch, agent,
	// stash entry, worktree, workflow, issue, ...) does not exist.
	// Code: "NOT_FOUND".
	ErrNotFound = errors.New("not found")

	// ErrConflict indicates a mutation could not complete because the
	// underlying state changed concurrently or git reported a merge
	// conflict (rebase, pull, cherry-pick). Use errors.Is to differentiate
	// from other failure modes. Code: "CONFLICT".
	ErrConflict = errors.New("conflict")

	// ErrAgentLimit indicates the engine has reached its MaxAgents cap and
	// the requested StartAgent/ResumeWithHistory was rejected. Code: "AGENT_LIMIT".
	ErrAgentLimit = errors.New("agent limit reached")

	// ErrNoForge indicates DetectForgeAuth found neither a GitHub nor a
	// GitLab credential — the caller cannot create MRs or fetch pipelines.
	// Code: "NO_FORGE". (Not strictly listed in the audit, but views need
	// to distinguish "no creds configured" from "creds rejected" — the
	// existing call sites at pr.go:93, branches.go:110, pipeline.go:202
	// only check err == nil today, which is ambiguous over the wire.)
	ErrNoForge = errors.New("no forge auth detected")

	// ErrRebaseInProgress indicates an operation was rejected because a
	// rebase is currently in progress on the repo. Code: "REBASE_IN_PROGRESS".
	// (Added because RebaseService.Continue/Skip/Abort need to differentiate
	// "no rebase active" from other failures; pure convenience sentinel.)
	ErrRebaseInProgress = errors.New("rebase already in progress")

	// ErrNoRebaseInProgress is the dual of ErrRebaseInProgress.
	// Code: "NO_REBASE_IN_PROGRESS".
	ErrNoRebaseInProgress = errors.New("no rebase in progress")

	// ErrPermissionDenied indicates the caller is not authorized (TCP mode
	// with missing/invalid bearer token, or filesystem-level EPERM from
	// git operations). Code: "PERMISSION_DENIED".
	ErrPermissionDenied = errors.New("permission denied")

	// ErrUnavailable indicates the daemon is reachable but the requested
	// subsystem is not ready (e.g. project loader not configured, jira
	// client not authenticated). Code: "UNAVAILABLE".
	ErrUnavailable = errors.New("service unavailable")

	// ErrInvalidRequest indicates the request itself was malformed in a way
	// the caller can fix: an unknown or cyclic task dependency, a missing
	// required field, an unknown enum value. Code: "BAD_REQUEST".
	//
	// Most handlers validate their own inputs before dispatching, so this
	// sentinel exists for the cases where only the owning subsystem can
	// tell — the queue accepts or rejects a whole DAG, and "task t3 depends
	// on unknown task t9" is not something an HTTP handler can check.
	ErrInvalidRequest = errors.New("invalid request")

	// ErrBeadsNotInstalled indicates the daemon host has no bd executable.
	// The message carries the command that offers to install it. Code:
	// "BEADS_NOT_INSTALLED".
	ErrBeadsNotInstalled = errors.New("bd is not installed")

	// ErrBeadsNotInitialized indicates bd is installed but the project or
	// repository has no .beads database. The message carries the command
	// that initialises one. Code: "BEADS_NOT_INITIALIZED".
	ErrBeadsNotInitialized = errors.New("beads is not initialised")

	// ErrBeadsFailed indicates a bd command failed. The message passes bd's
	// own stderr through. Code: "BEADS_FAILED".
	ErrBeadsFailed = errors.New("bd failed")

	// ErrCanceled indicates the operation was canceled via context. Code: "CANCELED".
	ErrCanceled = errors.New("canceled")
)
