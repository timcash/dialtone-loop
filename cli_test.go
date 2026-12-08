package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpVersionAndPrompt(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Run([]string{"help"}, &out, &errBuf); code != 0 {
		t.Fatalf("help exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "dialtone loop") {
		t.Fatalf("unexpected help output: %s", out.String())
	}
	out.Reset()
	if code := Run([]string{"prompt"}, &out, &errBuf); code != 0 {
		t.Fatalf("prompt exit=%d", code)
	}
	if !strings.Contains(out.String(), "dialtone <plugin> test") {
		t.Fatalf("prompt missing plugin test principle")
	}
}

func TestSelfTestAndDoctor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"plugins": []map[string]any{
				{"name": pluginName, "verified": true, "blob_digest": "sha256:2222222222222222222222222222222222222222222222222222222222222222"},
			},
		})
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	if code := Run([]string{"test", "--self", "--json", "--api", srv.URL, "--runs", "3"}, &out, &errBuf); code != 0 {
		t.Fatalf("self test exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep pluginTestReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if !rep.OK || rep.Schema != "dialtone.plugin.test.v1" || rep.Summary.Pass != 4 || rep.Metrics == nil || rep.Metrics.Runs != 3 {
		t.Fatalf("unexpected report: %+v", rep)
	}

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"doctor", "--json", "--api", srv.URL}, &out, &errBuf); code != 0 {
		t.Fatalf("doctor exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
}

func TestEndToEndSixStageLoop(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "loop-state")
	repoDir := filepath.Join(tmp, "target-plugin")
	t.Setenv("DIALTONE_LOOP_STATE_DIR", stateDir)

	// Create a minimal Go repo whose tests live in Go (not JSON).
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module example.com/target\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "work.go"), []byte("package target\ntype ExtraWrapper interface{ Do() int }\ntype Impl struct{}\nfunc (Impl) Do() int { return 42 }\nfunc Compute() int { return Impl{}.Do() }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "work_test.go"), []byte("package target\nimport \"testing\"\nfunc TestCompute(t *testing.T) { if Compute() != 42 { t.Fatal(\"bad\") } }\n"), 0o644)

	var out, errBuf bytes.Buffer

	// Stage 1: init locks Go verifier and captures baseline.
	if code := Run([]string{"init", "demo-loop", "--plugin", "target", "--repo", repoDir, "--metric", "loc<=10", "--runs", "1", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("init exit=%d stderr=%s", code, errBuf.String())
	}
	var st loopState
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode init json: %v", err)
	}
	if !st.Candidates[0].Eval.OK || st.VerifierSHA256 == "" {
		t.Fatalf("unexpected baseline: %+v", st)
	}

	// Stage 2, 3, 4 dry-run plans succeed and carry verifier lock.
	for _, stage := range []string{"adapt", "simplify", "speed"} {
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{stage, "demo-loop", "--dry-run", "--max-iters", "2", "--json"}, &out, &errBuf); code != 0 {
			t.Fatalf("%s dry-run exit=%d stderr=%s", stage, code, errBuf.String())
		}
		if !strings.Contains(out.String(), st.VerifierSHA256) {
			t.Fatalf("%s dry-run missing verifier lock", stage)
		}
	}

	// Simplify the implementation (remove ExtraWrapper abstraction) and record a candidate.
	_ = os.WriteFile(filepath.Join(repoDir, "work.go"), []byte("package target\nfunc Compute() int { return 42 }\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"check", "demo-loop", "--runs", "1", "--record", "simp-1", "--stage", "simplify", "--summary", "removed ExtraWrapper", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("check after simplify exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// Stage 5: research records novel hypothesis and rejects duplicates.
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"research", "demo-loop", "--record", "Constant Folding", "--summary", "inline constant return", "--source", "https://example.test/paper", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("research record exit=%d stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"research", "demo-loop", "--record", "Constant Folding"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected duplicate hypothesis to be rejected")
	}

	// Stage 6: compare baseline vs simp-1 + archive --pareto + promote --dry-run.
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"compare", "demo-loop", "baseline", "simp-1", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("compare exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"delta_abstractions": -3`) {
		t.Fatalf("expected -3 abstraction reduction in compare output: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"archive", "demo-loop", "--pareto", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("archive exit=%d stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"promote", "demo-loop", "simp-1", "--dry-run", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("promote exit=%d stderr=%s", code, errBuf.String())
	}

	// Tampering with locked work_test.go must fail closed!
	_ = os.WriteFile(filepath.Join(repoDir, "work_test.go"), []byte("package target\nimport \"testing\"\nfunc TestCompute(t *testing.T) {}\n"), 0o644)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"check", "demo-loop", "--runs", "1", "--json"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected tampered verifier to fail closed, got exit 0")
	}
	if !strings.Contains(out.String(), `"verifier_tampered": true`) {
		t.Fatalf("expected verifier_tampered=true in output: %s", out.String())
	}
}

func TestCompiledBinarySmoke(t *testing.T) {
	root, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "dialtone-loop")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, string(out))
	}
	cmd := exec.Command(bin, "test", "--offline", "--json", "--runs", "2")
	cmd.Env = append(os.Environ(), "DIALTONE_PLUGIN_NAME=loop")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("compiled smoke test failed: %v\n%s", err, string(out))
	}
	var rep pluginTestReport
	if err := json.Unmarshal(out, &rep); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if !rep.OK || rep.Plugin != "loop" {
		t.Fatalf("unexpected smoke report: %+v", rep)
	}
}
