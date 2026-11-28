package local

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// A command that prints one line of 30 MB keeps only a bounded end of it,
// in memory while it runs and in the record.
func TestRunShellBoundsOutput(t *testing.T) {
	var shells shellGroups
	res := shells.run(context.Background(), t.TempDir(),
		`head -c 30000000 /dev/zero | tr '\0' x; printf 'END\n'; exit 1`, nil, time.Minute)
	if res.Exit != 1 {
		t.Fatalf("exit = %d", res.Exit)
	}
	if n := len(res.Output); n > maxTailBytes+len("[cut] ...") || !strings.HasSuffix(res.Output, "xEND") ||
		!strings.HasPrefix(res.Output, "[cut] ...") {
		t.Fatalf("output: %d bytes, starts %q, ends %q", n, res.Output[:min(n, 20)], res.Output[max(0, n-20):])
	}
}

func TestTailWriterKeepsTheEnd(t *testing.T) {
	var w tailWriter
	var all bytes.Buffer
	for i := range 20000 {
		chunk := []byte(strings.Repeat(string(rune('a'+i%26)), 1+i%17))
		_, _ = w.Write(chunk)
		all.Write(chunk)
	}
	want := all.Bytes()[all.Len()-maxOutputBytes:]
	if got := w.String(); got != string(want) {
		t.Fatalf("kept %d bytes, not the last %d", len(got), maxOutputBytes)
	}
	if cap(w.buf) > 3*maxOutputBytes {
		t.Fatalf("the buffer grew to %d", cap(w.buf))
	}
	big := bytes.Repeat([]byte("y"), 3*maxOutputBytes)
	_, _ = w.Write(big)
	if got := w.String(); len(got) != maxOutputBytes || strings.Trim(got, "y") != "" {
		t.Fatalf("after a big write: %d bytes", len(got))
	}
}

func TestTailCutsLinesAndBytes(t *testing.T) {
	var lines []string
	for i := range 300 {
		lines = append(lines, strings.Repeat("é", 100)+string(rune('0'+i%10)))
	}
	got := tail(strings.Join(lines, "\n") + "\n")
	if !utf8.ValidString(got) || len(got) > maxTailBytes+len("[cut] ...") || !strings.HasSuffix(got, "9") ||
		strings.Count(got, "\n") >= checkTail {
		t.Fatalf("tail: %d bytes, %d lines, valid %v", len(got), strings.Count(got, "\n")+1, utf8.ValidString(got))
	}
	if got := tail("a\nb\n"); got != "a\nb" {
		t.Fatalf("short output = %q", got)
	}
}

// A land by itself starts only from ready_to_land: a run that a manual
// land left land_failed after the sweep listed it is not tried again.
func TestAutoLandOnlyFromReadyToLand(t *testing.T) {
	store, err := featurerun.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runs := featurerun.NewRegistry(store)
	land := &featurerun.Land{Attempt: 1, Outcome: featurerun.LandCheckFailed, Phase: featurerun.LandPhaseCheck,
		Repos: map[string]*featurerun.LandRepo{}}
	if err := runs.Put(&featurerun.Run{ID: "fr1", Project: "p", BeadsDir: t.TempDir(),
		State: featurerun.StateLandFailed, Land: land}); err != nil {
		t.Fatal(err)
	}
	s := &localFeatureService{runs: runs, now: time.Now}
	res, err := s.land(context.Background(), "fr1", project.FeatureRunsConfig{Check: "true"},
		service.FeatureLandOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != featurerun.LandRefused || !strings.Contains(res.Reason, "only from ready_to_land") {
		t.Fatalf("land = %+v", res)
	}
	if run, _ := runs.Get("fr1"); run.State != featurerun.StateLandFailed || run.Land.Attempt != 1 ||
		run.Land.Outcome != featurerun.LandCheckFailed {
		t.Fatalf("the record changed: %s %+v", run.State, run.Land)
	}
}
