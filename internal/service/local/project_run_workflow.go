package local

// The workflow of a feature run: cut from the local default branch, and in
// every repo or in none.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// createRunWorkflow creates a run's workflow. Unlike CreateWorkflow it keeps
// no partial result: when a repo fails, everything is undone.
func (s *localProjectService) createRunWorkflow(handle service.ProjectHandle,
	branch, baseDir string) (*service.FeatureWorkflow, error) {
	wf, createErr, err := s.createWorkflow(handle, branch, baseDir, project.BaseLocal)
	if wf == nil {
		return nil, err
	}
	if createErr == nil && err == nil {
		return wf, nil
	}
	var failed []string
	for name, wr := range wf.Repos {
		if wr.Error != "" {
			failed = append(failed, name+": "+wr.Error)
		}
	}
	slices.Sort(failed)
	cause := errors.Join(createErr, err)
	if len(failed) > 0 {
		cause = fmt.Errorf("%w: %s", cause, strings.Join(failed, "; "))
	}
	return nil, errors.Join(wrapErr(cause), s.discardWorkflow(handle, wf))
}

// discardWorkflow undoes a create: its worktrees, its local branches and its
// persisted entry. It never touches a remote.
func (s *localProjectService) discardWorkflow(handle service.ProjectHandle, wf *service.FeatureWorkflow) error {
	p, err := s.resolve(handle)
	if err != nil {
		return err
	}
	key, err := s.keyForHandle(handle)
	if err != nil {
		return err
	}
	if err := wf.Discard(); err != nil {
		return err // it stays listed, so `workflows remove` can finish
	}
	persisted, err := project.LoadWorkflows(key, p)
	if err != nil {
		return err
	}
	persisted = slices.DeleteFunc(persisted, func(other *service.FeatureWorkflow) bool {
		return other.BranchName == wf.BranchName && other.BaseDir == wf.BaseDir
	})
	return project.SaveWorkflows(key, persisted)
}
