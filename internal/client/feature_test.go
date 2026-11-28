package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
)

// A start runs the project's setup, an abandon its teardown and a land its
// check, each as long as check_timeout_secs, which may be far above the
// client's backstop. So only the caller's ctx bounds them; a short call such
// as status keeps the backstop.
func TestFeatureLongCallsOutliveTheBackstop(t *testing.T) {
	const delay = 300 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		_ = json.NewEncoder(w).Encode(api.APIResponse{Success: true, Data: map[string]any{}})
	}))
	defer srv.Close()
	c := NewClient(srv.URL)
	c.httpClient.Timeout = delay / 6
	ctx := context.Background()

	if _, err := c.FeatureStart(ctx, api.FeatureStartRequest{}); err != nil {
		t.Errorf("start: %v", err)
	}
	if _, err := c.FeatureAbandon(ctx, api.FeatureAbandonRequest{}); err != nil {
		t.Errorf("abandon: %v", err)
	}
	if _, err := c.FeatureLand(ctx, api.FeatureLandRequest{}); err != nil {
		t.Errorf("land: %v", err)
	}
	if _, err := c.FeatureStatus(ctx, api.FeatureRunRequest{}); err == nil {
		t.Error("status outlived the backstop")
	}

	short, cancel := context.WithTimeout(ctx, delay/6)
	defer cancel()
	if _, err := c.FeatureStart(short, api.FeatureStartRequest{}); err == nil {
		t.Error("start outlived the caller's ctx")
	}
}
