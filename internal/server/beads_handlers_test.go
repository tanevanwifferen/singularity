package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/service/fake"
)

func beadsRequest(t *testing.T, stub *fake.BeadsStub, method, path, body string) (*httptest.ResponseRecorder, api.APIResponse) {
	t.Helper()
	s := &Server{Services: &service.Services{Beads: stub}}
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var resp api.APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return rec, resp
}

func TestBeadsErrorCodesOnTheWire(t *testing.T) {
	cases := []struct {
		err    error
		code   string
		status int
	}{
		{service.ErrBeadsNotInstalled, api.ErrCodeBeadsNotInstalled, http.StatusServiceUnavailable},
		{service.ErrBeadsNotInitialized, api.ErrCodeBeadsNotInitialized, http.StatusConflict},
		{service.ErrBeadsFailed, api.ErrCodeBeadsFailed, http.StatusBadGateway},
		{service.ErrNotFound, api.ErrCodeNotFound, http.StatusNotFound},
	}
	for _, c := range cases {
		stub := fake.NewBeadsStub()
		stub.ListFn = func(context.Context, service.BeadsTarget, service.BeadsListFilter) (*service.BeadsResult, error) {
			return nil, fmt.Errorf("stderr from bd: %w", c.err)
		}
		rec, resp := beadsRequest(t, stub, http.MethodPost, "/api/beads/list", `{"project":"proj-x"}`)
		if rec.Code != c.status || resp.Code != c.code {
			t.Errorf("%v: status=%d code=%s, want %d %s", c.err, rec.Code, resp.Code, c.status, c.code)
		}
		if !strings.Contains(resp.Error, "stderr from bd") {
			t.Errorf("%v: the message was lost: %q", c.err, resp.Error)
		}
	}
}

func TestBeadsHandlersPassTargetAndFilter(t *testing.T) {
	stub := fake.NewBeadsStub()
	var got service.BeadsTarget
	var filter service.BeadsListFilter
	stub.ReadyFn = func(_ context.Context, target service.BeadsTarget, f service.BeadsListFilter) (*service.BeadsResult, error) {
		got, filter = target, f
		return &service.BeadsResult{Project: "proj-x", BeadsDir: "/x/.beads"}, nil
	}
	rec, _ := beadsRequest(t, stub, http.MethodPost, "/api/beads/ready",
		`{"project":"proj-x","repo":"/code/x","filter":{"assignee":"a","limit":3}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if got.Project != "proj-x" || got.Repo != "/code/x" || filter.Assignee != "a" || filter.Limit != 3 {
		t.Errorf("target=%+v filter=%+v", got, filter)
	}
	// The envelope always names what it resolved.
	for _, key := range []string{`"project":"proj-x"`, `"beads_dir":"/x/.beads"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("body lacks %s: %s", key, rec.Body)
		}
	}
}

func TestBeadsHandlersRejectBadRequests(t *testing.T) {
	stub := fake.NewBeadsStub()
	stub.ShowFn = func(context.Context, service.BeadsTarget, string) (*service.BeadsResult, error) {
		return nil, errors.New("the service must not be reached")
	}
	cases := []struct{ path, body string }{
		{"/api/beads/show", `{"project":"p","id":"--force"}`},
		{"/api/beads/show", `{"project":"p","id":""}`},
		{"/api/beads/close", `{"project":"p","id":"a b"}`},
		{"/api/beads/dep/add", `{"project":"p","id":"t-1","depends_on":"-x"}`},
		{"/api/beads/create", `{"project":"p","spec":{}}`},
		{"/api/beads/comment", `{"project":"p","id":"t-1"}`},
		{"/api/beads/list", `{"repo":"relative/../path"}`},
		{"/api/beads/list", `not json`},
	}
	for _, c := range cases {
		rec, resp := beadsRequest(t, stub, http.MethodPost, c.path, c.body)
		if rec.Code != http.StatusBadRequest || resp.Code != api.ErrCodeBadRequest {
			t.Errorf("%s %s: status=%d code=%s %s", c.path, c.body, rec.Code, resp.Code, resp.Error)
		}
	}
}

// The codes of the graph verb's own errors (plan section 3.9): an unknown
// bead, and a cycle.
func TestBeadsGraphErrorCodesOnTheWire(t *testing.T) {
	for sentinel, want := range map[error]struct {
		code   string
		status int
	}{
		service.ErrConflict: {api.ErrCodeConflict, http.StatusConflict},
		service.ErrNotFound: {api.ErrCodeNotFound, http.StatusNotFound},
	} {
		stub := fake.NewBeadsStub()
		stub.GraphFn = func(context.Context, service.BeadsTarget, string, service.BeadsGraphOptions) (*service.BeadsGraph, error) {
			return nil, fmt.Errorf("graph of t-1: %w", sentinel)
		}
		rec, resp := beadsRequest(t, stub, http.MethodPost, "/api/beads/graph", `{"project":"proj-x","id":"t-1"}`)
		if rec.Code != want.status || resp.Code != want.code {
			t.Errorf("%v: status=%d code=%s, want %d %s", sentinel, rec.Code, resp.Code, want.status, want.code)
		}
	}
}
