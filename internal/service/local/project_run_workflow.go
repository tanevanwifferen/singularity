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

// featureRuns is the project's feature_runs config, as projects.json has it
// now. A config with a wrong value is ErrInvalidRequest.
func (s *localProjectService) featureRuns(handle service.ProjectHandle) (project.FeatureRunsConfig, error) {
	if s == nil || s.loader == nil {
		return project.FeatureRunsConfig{}, service.ErrUnavailable
	}
	key, err := s.keyForHandle(handle)
	if err != nil {
		return project.FeatureRunsConfig{}, err
	}
	cfg, err := s.loader.FeatureRuns(key)
	if err != nil {
		return project.FeatureRunsConfig{}, invalidBeads("%v", err)
	}
	return cfg, nil
}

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
