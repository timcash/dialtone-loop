package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type loopEvalResult struct {
	OK               bool              `json:"ok"`
	GoalMet          bool              `json:"goal_met"`
	VerifierLocked   bool              `json:"verifier_locked"`
	VerifierSHA256   string            `json:"verifier_sha256"`
	VerifierTampered bool              `json:"verifier_tampered,omitempty"`
	MetricValue      float64           `json:"metric_value"`
	P50MS            float64           `json:"p50_ms"`
	P95MS            float64           `json:"p95_ms"`
	Runs             int               `json:"runs"`
	Complexity       complexityMetrics `json:"complexity"`
	Node             string            `json:"node"`
	GitSHA           string            `json:"git_sha,omitempty"`
	Detail           string            `json:"detail"`
	Error            string            `json:"error,omitempty"`
}

type loopCandidate struct {
	ID         string         `json:"id"`
	Stage      string         `json:"stage"`
	ParentID   string         `json:"parent_id,omitempty"`
	Model      string         `json:"model,omitempty"`
	Summary    string         `json:"summary"`
	DiffSHA256 string         `json:"diff_sha256,omitempty"`
	Kept       bool           `json:"kept"`
	CreatedAt  string         `json:"created_at"`
	Eval       loopEvalResult `json:"eval"`
}

type researchHypothesis struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	Source    string `json:"source,omitempty"`
	Query     string `json:"query,omitempty"`
	CreatedAt string `json:"created_at"`
}

type loopState struct {
	Schema         string               `json:"schema"`
	ID             string               `json:"id"`
	Plugin         string               `json:"plugin"`
	RepoDir        string               `json:"repo_dir"`
	Node           string               `json:"node"`
	EvalMode       string               `json:"eval_mode"` // "plugin" or "go-test"
	Metric         metricConstraint     `json:"metric"`
	Budget         string               `json:"budget"`
	VerifierFiles  []string             `json:"verifier_files"`
	VerifierSHA256 string               `json:"verifier_sha256"`
	CreatedAt      string               `json:"created_at"`
	BestID         string               `json:"best_id"`
	Candidates     []loopCandidate      `json:"candidates"`
	Hypotheses     []researchHypothesis `json:"hypotheses,omitempty"`
}

func loopStateBaseDir() string {
	if d := os.Getenv("DIALTONE_LOOP_STATE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("DIALTONE_CHANNEL_DATA_DIR"); d != "" {
		return filepath.Join(d, "loops")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".dialtone", "loops")
}

func loopStatePath(id string) string {
	return filepath.Join(loopStateBaseDir(), id+".json")
}

func saveLoopState(st loopState) error {
	path := loopStatePath(st.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	syncLoopToEarth(st)
	return nil
}

func loadLoopState(id string) (loopState, error) {
	raw, err := os.ReadFile(loopStatePath(id))
	if err != nil {
		return loopState{}, fmt.Errorf("loop %q not found (run dialtone loop init first): %w", id, err)
	}
	var st loopState
	if err := json.Unmarshal(raw, &st); err != nil {
		return loopState{}, err
	}
	return st, nil
}

func runLoopInit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop init <id> --plugin <name> --repo <dir> --metric \"p95_ms<=40\" [--node <peer>] [--eval go-test|plugin] [--budget 15m] [--runs 3] [--verifier f1,f2] [--json]")
		return 0
	}
	id := strings.TrimSpace(args[0])
	plugin := ""
	repoDir := "."
	metricExpr := "p95_ms<=40"
	node := os.Getenv("DIALTONE_NODE")
	if node == "" {
		node = "local"
	}
	evalMode := "go-test"
	budget := "15m"
	runs := 3
	var explicitVerifiers []string
	wantJSON := false

	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--plugin":
			i++
			if i >= len(args) {
				return 2
			}
			plugin = args[i]
		case "--repo":
			i++
			if i >= len(args) {
				return 2
			}
			repoDir = args[i]
		case "--metric":
			i++
			if i >= len(args) {
				return 2
			}
			metricExpr = args[i]
		case "--node":
			i++
			if i >= len(args) {
				return 2
			}
			node = args[i]
		case "--eval":
			i++
			if i >= len(args) {
				return 2
			}
			evalMode = args[i]
		case "--budget":
			i++
			if i >= len(args) {
				return 2
			}
			budget = args[i]
		case "--runs":
			i++
			if i >= len(args) {
				return 2
			}
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 50 {
				_, _ = fmt.Fprintf(stderr, "invalid --runs %q\n", args[i])
				return 2
			}
			runs = n
		case "--verifier":
			i++
			if i >= len(args) {
				return 2
			}
			for _, f := range strings.Split(args[i], ",") {
				if t := strings.TrimSpace(f); t != "" {
					explicitVerifiers = append(explicitVerifiers, t)
				}
			}
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown init flag %q\n", args[i])
			return 2
		}
	}
	if plugin == "" {
		_, _ = fmt.Fprintln(stderr, "--plugin <name> is required")
		return 2
	}
	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resolve repo dir: %v\n", err)
		return 1
	}
	mc, err := parseMetricConstraint(metricExpr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}

	verifiers := explicitVerifiers
	if len(verifiers) == 0 {
		verifiers, err = discoverVerifierFiles(absRepo)
		if err != nil || len(verifiers) == 0 {
			_, _ = fmt.Fprintf(stderr, "no Go verifier files (*_test.go / selftest.go) found in %s\n", absRepo)
			return 1
		}
	}
	lockHash, err := hashVerifierFiles(absRepo, verifiers)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	st := loopState{
		Schema:         "dialtone.loop.v1",
		ID:             id,
		Plugin:         plugin,
		RepoDir:        absRepo,
		Node:           node,
		EvalMode:       evalMode,
		Metric:         mc,
		Budget:         budget,
		VerifierFiles:  verifiers,
		VerifierSHA256: lockHash,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
	}

	eval := evaluateLoop(st, node, runs)
	baseline := loopCandidate{
		ID:        "baseline",
		Stage:     "init",
		Summary:   "initial baseline before adaptation",
		Kept:      true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Eval:      eval,
	}
	st.BestID = baseline.ID
	st.Candidates = []loopCandidate{baseline}
	if err := saveLoopState(st); err != nil {
		_, _ = fmt.Fprintf(stderr, "save loop state: %v\n", err)
		return 1
	}

	if wantJSON {
		writeJSON(stdout, st)
	} else {
		_, _ = fmt.Fprintf(stdout, "loop %s initialized (plugin=%s node=%s metric=%s)\n", st.ID, st.Plugin, st.Node, st.Metric.Raw)
		_, _ = fmt.Fprintf(stdout, "verifier_lock: %s (%d files)\n", st.VerifierSHA256, len(st.VerifierFiles))
		_, _ = fmt.Fprintf(stdout, "baseline: ok=%v goal_met=%v p50=%.2fms p95=%.2fms loc=%d abstractions=%d\n",
			eval.OK, eval.GoalMet, eval.P50MS, eval.P95MS, eval.Complexity.LOC, eval.Complexity.Abstractions)
	}
	return 0
}

func runLoopCheck(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop check <id> [--node <peer>] [--runs N] [--record <cand-id> --stage <name> --summary <text>] [--json]")
		return 0
	}
	id := args[0]
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	node := st.Node
	runs := 3
	recordID := ""
	stage := "check"
	summary := ""
	wantJSON := false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--node":
			i++
			if i >= len(args) {
				return 2
			}
			node = args[i]
		case "--runs":
			i++
			if i >= len(args) {
				return 2
			}
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 50 {
				return 2
			}
			runs = n
		case "--record":
			i++
			if i >= len(args) {
				return 2
			}
			recordID = args[i]
		case "--stage":
			i++
			if i >= len(args) {
				return 2
			}
			stage = args[i]
		case "--summary":
			i++
			if i >= len(args) {
				return 2
			}
			summary = args[i]
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown check flag %q\n", args[i])
			return 2
		}
	}

	eval := evaluateLoop(st, node, runs)
	if recordID != "" && !eval.VerifierTampered {
		cand := loopCandidate{
			ID:        recordID,
			Stage:     stage,
			ParentID:  st.BestID,
			Summary:   summary,
			Kept:      eval.OK,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Eval:      eval,
		}
		st.Candidates = append(st.Candidates, cand)
		if eval.OK && isBetterCandidate(eval, findBestCandidate(st).Eval) {
			st.BestID = cand.ID
		}
		_ = saveLoopState(st)
	}

	if wantJSON {
		writeJSON(stdout, eval)
	} else {
		_, _ = fmt.Fprintf(stdout, "loop=%s ok=%v goal_met=%v verifier_locked=%v p50=%.2fms p95=%.2fms loc=%d abstractions=%d\n",
			st.ID, eval.OK, eval.GoalMet, eval.VerifierLocked, eval.P50MS, eval.P95MS, eval.Complexity.LOC, eval.Complexity.Abstractions)
		if eval.Error != "" {
			_, _ = fmt.Fprintf(stderr, "error: %s\n", eval.Error)
		}
	}
	if eval.VerifierTampered || !eval.OK {
		return 1
	}
	return 0
}

func runLoopStageDispatch(stage string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintf(stdout, "usage: dialtone loop %s <id> [--nodes n1,n2] [--models claude,codex,agy,grok] [--max-iters N] [--target-ms N] [--runs N] [--dry-run] [--json]\n", stage)
		return 0
	}
	id := args[0]
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	nodes := []string{st.Node}
	models := []string{"claude", "codex", "agy", "grok"}
	maxIters := 4
	runs := 3
	targetMS := st.Metric.Target
	dryRun := false
	wantJSON := false

	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--nodes", "--node":
			i++
			if i >= len(args) {
				return 2
			}
			nodes = splitCSV(args[i])
		case "--models", "--model":
			i++
			if i >= len(args) {
				return 2
			}
			models = splitCSV(args[i])
		case "--max-iters":
			i++
			if i >= len(args) {
				return 2
			}
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 50 {
				return 2
			}
			maxIters = n
		case "--runs":
			i++
			if i >= len(args) {
				return 2
			}
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 50 {
				return 2
			}
			runs = n
		case "--target-ms":
			i++
			if i >= len(args) {
				return 2
			}
			v, err := strconv.ParseFloat(args[i], 64)
			if err != nil || v <= 0 {
				return 2
			}
			targetMS = v
		case "--dry-run":
			dryRun = true
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown %s flag %q\n", stage, args[i])
			return 2
		}
	}

	// Verify immutable verifier hash before starting any stage.
	curHash, err := hashVerifierFiles(st.RepoDir, st.VerifierFiles)
	if err != nil || curHash != st.VerifierSHA256 {
		_, _ = fmt.Fprintf(stderr, "verifier lock mismatch: expected %s got %s (refusing %s)\n", st.VerifierSHA256, curHash, stage)
		return 1
	}

	best := findBestCandidate(st)
	planSteps := make([]map[string]any, 0, maxIters)
	for iter := 0; iter < maxIters; iter++ {
		model := models[iter%len(models)]
		node := nodes[iter%len(nodes)]
		prompt := buildStagePrompt(stage, st, best, targetMS, iter+1)
		argv := []string{dialtoneBinPath(), "agent", model, "--workdir", st.RepoDir, "--prompt", prompt}
		if dryRun {
			argv = append(argv, "--dry-run")
		}
		planSteps = append(planSteps, map[string]any{
			"iter":   iter + 1,
			"stage":  stage,
			"model":  model,
			"node":   node,
			"argv":   argv,
			"prompt": prompt,
		})
	}

	if dryRun {
		out := map[string]any{
			"schema":          "dialtone.loop.plan.v1",
			"loop_id":         st.ID,
			"stage":           stage,
			"dry_run":         true,
			"verifier_sha256": st.VerifierSHA256,
			"best_candidate":  best.ID,
			"runs":            runs,
			"steps":           planSteps,
		}
		if wantJSON {
			writeJSON(stdout, out)
		} else {
			_, _ = fmt.Fprintf(stdout, "dry-run plan: loop=%s stage=%s iters=%d best=%s verifier=%s\n",
				st.ID, stage, len(planSteps), best.ID, st.VerifierSHA256)
			for _, step := range planSteps {
				_, _ = fmt.Fprintf(stdout, "  iter %d: model=%s node=%s -> dialtone agent %s --workdir %s\n",
					step["iter"], step["model"], step["node"], step["model"], st.RepoDir)
			}
		}
		return 0
	}

	// Live execution loop: dispatch dialtone agent turn, reject duplicate diffs,
	// verify locked Go verifier, keep improvement or revert git working tree.
	seenDiffs := map[string]bool{}
	for _, c := range st.Candidates {
		if c.DiffSHA256 != "" {
			seenDiffs[c.DiffSHA256] = true
		}
	}

	var results []loopCandidate
	for idx, step := range planSteps {
		model := step["model"].(string)
		node := step["node"].(string)
		prompt := step["prompt"].(string)
		cmd := exec.Command(dialtoneBinPath(), "agent", model, "--workdir", st.RepoDir, "--prompt", prompt)
		var agentOut bytes.Buffer
		cmd.Stdout = &agentOut
		cmd.Stderr = &agentOut
		_ = cmd.Run()

		diffHash := gitDiffSHA256(st.RepoDir)
		candID := fmt.Sprintf("%s-%d-%s", stage, len(st.Candidates), model)
		if diffHash == "" || seenDiffs[diffHash] {
			cand := loopCandidate{
				ID:         candID,
				Stage:      stage,
				ParentID:   st.BestID,
				Model:      model,
				Summary:    "novelty rejection: no-op or duplicate diff",
				DiffSHA256: diffHash,
				Kept:       false,
				CreatedAt:  time.Now().UTC().Format(time.RFC3339),
			}
			st.Candidates = append(st.Candidates, cand)
			results = append(results, cand)
			continue
		}
		seenDiffs[diffHash] = true

		eval := evaluateLoop(st, node, runs)
		kept := shouldKeepStageCandidate(stage, best.Eval, eval)
		if kept {
			best = loopCandidate{
				ID:         candID,
				Stage:      stage,
				ParentID:   st.BestID,
				Model:      model,
				Summary:    fmt.Sprintf("kept %s iter %d via %s", stage, idx+1, model),
				DiffSHA256: diffHash,
				Kept:       true,
				CreatedAt:  time.Now().UTC().Format(time.RFC3339),
				Eval:       eval,
			}
			st.BestID = best.ID
			st.Candidates = append(st.Candidates, best)
			results = append(results, best)
		} else {
			revertWorkingTree(st.RepoDir)
			cand := loopCandidate{
				ID:         candID,
				Stage:      stage,
				ParentID:   st.BestID,
				Model:      model,
				Summary:    fmt.Sprintf("reverted %s iter %d via %s", stage, idx+1, model),
				DiffSHA256: diffHash,
				Kept:       false,
				CreatedAt:  time.Now().UTC().Format(time.RFC3339),
				Eval:       eval,
			}
			st.Candidates = append(st.Candidates, cand)
			results = append(results, cand)
		}
		_ = saveLoopState(st)
		if stage == "adapt" && best.Eval.OK && best.Eval.GoalMet {
			break
		}
	}

	if wantJSON {
		writeJSON(stdout, map[string]any{
			"loop_id": st.ID,
			"stage":   stage,
			"best_id": st.BestID,
			"results": results,
		})
	} else {
		_, _ = fmt.Fprintf(stdout, "completed %s: %d iterations, best=%s\n", stage, len(results), st.BestID)
	}
	return 0
}

func runLoopResearch(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop research <id> --query \"<topic>\" [--record \"<title>\" --summary \"<text>\" --source \"<url>\"] [--dry-run] [--json]")
		return 0
	}
	id := args[0]
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	query := ""
	recordTitle := ""
	recordSummary := ""
	recordSource := ""
	model := "claude"
	dryRun := false
	wantJSON := false

	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--query":
			i++
			if i >= len(args) {
				return 2
			}
			query = args[i]
		case "--record":
			i++
			if i >= len(args) {
				return 2
			}
			recordTitle = args[i]
		case "--summary":
			i++
			if i >= len(args) {
				return 2
			}
			recordSummary = args[i]
		case "--source":
			i++
			if i >= len(args) {
				return 2
			}
			recordSource = args[i]
		case "--model":
			i++
			if i >= len(args) {
				return 2
			}
			model = args[i]
		case "--dry-run":
			dryRun = true
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown research flag %q\n", args[i])
			return 2
		}
	}

	if recordTitle != "" {
		for _, h := range st.Hypotheses {
			if strings.EqualFold(h.Title, recordTitle) {
				_, _ = fmt.Fprintf(stderr, "novelty rejection: hypothesis %q already exists in archive\n", recordTitle)
				return 1
			}
		}
		hyp := researchHypothesis{
			ID:        fmt.Sprintf("lit-%d", len(st.Hypotheses)+1),
			Title:     recordTitle,
			Summary:   recordSummary,
			Source:    recordSource,
			Query:     query,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		st.Hypotheses = append(st.Hypotheses, hyp)
		if err := saveLoopState(st); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		if wantJSON {
			writeJSON(stdout, hyp)
		} else {
			_, _ = fmt.Fprintf(stdout, "recorded novel hypothesis %s: %s\n", hyp.ID, hyp.Title)
		}
		return 0
	}

	if query == "" {
		_, _ = fmt.Fprintln(stderr, "--query \"<topic>\" or --record \"<title>\" is required")
		return 2
	}
	var prior []string
	for _, h := range st.Hypotheses {
		prior = append(prior, h.Title)
	}
	best := findBestCandidate(st)
	prompt := fmt.Sprintf(
		"Stage 5 (research) for plugin %s (goal %s, current p95=%.2fms loc=%d abstractions=%d). Search literature and open source for: %s. Exclude already-recorded ideas: [%s]. Return 2-5 cited alternative methods ready for Stage 6 A/B comparison.",
		st.Plugin, st.Metric.Raw, best.Eval.P95MS, best.Eval.Complexity.LOC, best.Eval.Complexity.Abstractions, query, strings.Join(prior, "; "),
	)
	plan := map[string]any{
		"schema":           "dialtone.loop.research.v1",
		"loop_id":          st.ID,
		"query":            query,
		"model":            model,
		"excluded_prior":   prior,
		"dry_run":          dryRun,
		"dispatch_command": []string{dialtoneBinPath(), "agent", model, "--prompt", prompt},
		"prompt":           prompt,
	}
	if wantJSON {
		writeJSON(stdout, plan)
	} else {
		_, _ = fmt.Fprintf(stdout, "research plan for %s (model=%s, excluded=%d prior ideas):\n%s\n", st.ID, model, len(prior), prompt)
	}
	return 0
}

func runLoopCompare(args []string, stdout, stderr io.Writer) int {
	if len(args) < 3 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop compare <id> <cand-a> <cand-b> [--json]")
		return 0
	}
	id, candA, candB := args[0], args[1], args[2]
	wantJSON := false
	for _, a := range args[3:] {
		if a == "--json" {
			wantJSON = true
		} else {
			_, _ = fmt.Fprintf(stderr, "unknown compare flag %q\n", a)
			return 2
		}
	}
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	a, okA := findCandidate(st, candA)
	b, okB := findCandidate(st, candB)
	if !okA || !okB {
		_, _ = fmt.Fprintf(stderr, "candidate not found (a=%q found=%v, b=%q found=%v)\n", candA, okA, candB, okB)
		return 1
	}

	verdict := "pareto_tradeoff"
	if dominates(a.Eval, b.Eval) {
		verdict = a.ID + "_dominates"
	} else if dominates(b.Eval, a.Eval) {
		verdict = b.ID + "_dominates"
	}

	rep := map[string]any{
		"schema":             "dialtone.loop.compare.v1",
		"loop_id":            st.ID,
		"metric":             st.Metric.Raw,
		"verifier_sha256":    st.VerifierSHA256,
		"cand_a":             a,
		"cand_b":             b,
		"delta_p95_ms":       round3(b.Eval.P95MS - a.Eval.P95MS),
		"delta_p50_ms":       round3(b.Eval.P50MS - a.Eval.P50MS),
		"delta_loc":          b.Eval.Complexity.LOC - a.Eval.Complexity.LOC,
		"delta_abstractions": b.Eval.Complexity.Abstractions - a.Eval.Complexity.Abstractions,
		"verdict":            verdict,
	}
	if wantJSON {
		writeJSON(stdout, rep)
	} else {
		_, _ = fmt.Fprintf(stdout, "compare %s vs %s (metric %s): verdict=%s\n", a.ID, b.ID, st.Metric.Raw, verdict)
		_, _ = fmt.Fprintf(stdout, "  %-16s ok=%-5v goal=%-5v p50=%.2fms p95=%.2fms loc=%d abstractions=%d\n",
			a.ID, a.Eval.OK, a.Eval.GoalMet, a.Eval.P50MS, a.Eval.P95MS, a.Eval.Complexity.LOC, a.Eval.Complexity.Abstractions)
		_, _ = fmt.Fprintf(stdout, "  %-16s ok=%-5v goal=%-5v p50=%.2fms p95=%.2fms loc=%d abstractions=%d\n",
			b.ID, b.Eval.OK, b.Eval.GoalMet, b.Eval.P50MS, b.Eval.P95MS, b.Eval.Complexity.LOC, b.Eval.Complexity.Abstractions)
	}
	return 0
}

func runLoopArchive(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop archive <id> [--pareto] [--json]")
		return 0
	}
	id := args[0]
	paretoOnly := false
	wantJSON := false
	for _, a := range args[1:] {
		switch a {
		case "--pareto":
			paretoOnly = true
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown archive flag %q\n", a)
			return 2
		}
	}
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	list := st.Candidates
	if paretoOnly {
		list = paretoFrontier(st.Candidates)
	}
	if wantJSON {
		writeJSON(stdout, map[string]any{
			"schema":          "dialtone.loop.archive.v1",
			"loop_id":         st.ID,
			"best_id":         st.BestID,
			"verifier_sha256": st.VerifierSHA256,
			"pareto_only":     paretoOnly,
			"candidates":      list,
			"hypotheses":      st.Hypotheses,
		})
	} else {
		_, _ = fmt.Fprintf(stdout, "loop %s (best=%s, total=%d, shown=%d, hypotheses=%d)\n",
			st.ID, st.BestID, len(st.Candidates), len(list), len(st.Hypotheses))
		for _, c := range list {
			star := " "
			if c.ID == st.BestID {
				star = "*"
			}
			_, _ = fmt.Fprintf(stdout, "%s %-18s stage=%-8s ok=%-5v goal=%-5v p95=%6.2fms loc=%-5d abs=%-3d kept=%v\n",
				star, c.ID, c.Stage, c.Eval.OK, c.Eval.GoalMet, c.Eval.P95MS, c.Eval.Complexity.LOC, c.Eval.Complexity.Abstractions, c.Kept)
		}
	}
	return 0
}

func runLoopPromote(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(stdout, "usage: dialtone loop promote <id> <candidate> [--dry-run] [--json]")
		return 0
	}
	id, candID := args[0], args[1]
	dryRun := true
	wantJSON := false
	for _, a := range args[2:] {
		switch a {
		case "--dry-run":
			dryRun = true
		case "--json":
			wantJSON = true
		default:
			_, _ = fmt.Fprintf(stderr, "unknown promote flag %q\n", a)
			return 2
		}
	}
	st, err := loadLoopState(id)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	cand, ok := findCandidate(st, candID)
	if !ok {
		_, _ = fmt.Fprintf(stderr, "candidate %q not found in loop %s\n", candID, id)
		return 1
	}
	if !cand.Eval.OK || cand.Eval.VerifierTampered {
		_, _ = fmt.Fprintf(stderr, "refusing to promote %s: ok=%v tampered=%v\n", cand.ID, cand.Eval.OK, cand.Eval.VerifierTampered)
		return 1
	}
	steps := []string{
		fmt.Sprintf("cd %s && ./%s.sh build", st.RepoDir, st.Plugin),
		fmt.Sprintf("dialtone plugin install %s --file %s/dist/dialtone-%s-<os>-<arch>", st.Plugin, st.RepoDir, st.Plugin),
		fmt.Sprintf("dialtone %s test --json", st.Plugin),
	}
	rep := map[string]any{
		"schema":          "dialtone.loop.promote.v1",
		"loop_id":         st.ID,
		"candidate":       cand.ID,
		"dry_run":         dryRun,
		"verifier_sha256": st.VerifierSHA256,
		"approval_steps":  steps,
	}
	if wantJSON {
		writeJSON(stdout, rep)
	} else {
		_, _ = fmt.Fprintf(stdout, "promotion plan for %s/%s (human approval required):\n", st.ID, cand.ID)
		for i, s := range steps {
			_, _ = fmt.Fprintf(stdout, "  %d. %s\n", i+1, s)
		}
	}
	return 0
}

func evaluateLoop(st loopState, node string, runs int) loopEvalResult {
	res := loopEvalResult{
		Node: node,
		Runs: runs,
	}
	curHash, err := hashVerifierFiles(st.RepoDir, st.VerifierFiles)
	if err != nil {
		res.Error = err.Error()
		res.Detail = "failed to hash verifier files"
		return res
	}
	res.VerifierSHA256 = curHash
	if curHash != st.VerifierSHA256 {
		res.VerifierTampered = true
		res.Detail = "verifier files modified after init lock"
		res.Error = fmt.Sprintf("expected %s, got %s", st.VerifierSHA256, curHash)
		return res
	}
	res.VerifierLocked = true

	comp, err := measureRepoComplexity(st.RepoDir)
	if err != nil {
		res.Error = err.Error()
		res.Detail = "complexity measurement failed"
		return res
	}
	res.Complexity = comp
	res.GitSHA = gitHeadSHA(st.RepoDir)

	samples := make([]float64, 0, runs)
	allPassed := true
	var lastErr string
	for i := 0; i < runs; i++ {
		t0 := time.Now()
		var cmd *exec.Cmd
		if st.EvalMode == "plugin" {
			if node == "" || node == "local" || node == os.Getenv("DIALTONE_NODE") {
				cmd = exec.Command(dialtoneBinPath(), st.Plugin, "test", "--json")
			} else {
				cmd = exec.Command(dialtoneBinPath(), "exec", "--node", node, "--", "dialtone", st.Plugin, "test", "--json")
			}
		} else {
			cmd = exec.Command("go", "test", "-count=1", "./...")
			cmd.Dir = st.RepoDir
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		runErr := cmd.Run()
		elapsedMS := float64(time.Since(t0).Microseconds()) / 1000.0
		samples = append(samples, elapsedMS)
		if runErr != nil {
			allPassed = false
			lastErr = strings.TrimSpace(out.String())
			if len(lastErr) > 300 {
				lastErr = lastErr[len(lastErr)-300:]
			}
			break
		}
	}

	p50, p95 := percentilesMS(samples)
	res.P50MS = p50
	res.P95MS = p95
	res.OK = allPassed
	if !allPassed {
		res.Error = lastErr
		res.Detail = "verifier failed"
		return res
	}

	val := extractMetricValue(st.Metric.Key, res)
	res.MetricValue = val
	res.GoalMet = st.Metric.evaluate(val)
	res.Detail = fmt.Sprintf("%s=%.2f (target %s)", st.Metric.Key, val, st.Metric.Raw)
	return res
}

func extractMetricValue(key string, res loopEvalResult) float64 {
	switch strings.ToLower(key) {
	case "p50_ms":
		return res.P50MS
	case "p95_ms", "latency_ms", "wall_ms":
		return res.P95MS
	case "loc":
		return float64(res.Complexity.LOC)
	case "files":
		return float64(res.Complexity.Files)
	case "abstractions":
		return float64(res.Complexity.Abstractions)
	default:
		return res.P95MS
	}
}

func shouldKeepStageCandidate(stage string, best, cand loopEvalResult) bool {
	if !cand.OK || cand.VerifierTampered || !cand.VerifierLocked {
		return false
	}
	switch stage {
	case "adapt":
		if !best.OK {
			return true
		}
		if cand.GoalMet && !best.GoalMet {
			return true
		}
		return isBetterCandidate(cand, best)
	case "simplify":
		// Capability-Preserving Evolution: must strictly drop complexity without regressing p95 > 5%.
		if cand.P95MS > best.P95MS*1.05+1.0 {
			return false
		}
		return cand.Complexity.LOC < best.Complexity.LOC || cand.Complexity.Abstractions < best.Complexity.Abstractions
	case "speed":
		// Must strictly improve p95_ms without adding abstractions.
		if cand.Complexity.Abstractions > best.Complexity.Abstractions {
			return false
		}
		return cand.P95MS < best.P95MS
	default:
		return isBetterCandidate(cand, best)
	}
}

func isBetterCandidate(a, b loopEvalResult) bool {
	if a.OK != b.OK {
		return a.OK
	}
	if a.GoalMet != b.GoalMet {
		return a.GoalMet
	}
	if a.P95MS != b.P95MS {
		return a.P95MS < b.P95MS
	}
	if a.Complexity.Abstractions != b.Complexity.Abstractions {
		return a.Complexity.Abstractions < b.Complexity.Abstractions
	}
	return a.Complexity.LOC < b.Complexity.LOC
}

// dominates returns true if a is >= b on all objectives and strictly better on at least one.
func dominates(a, b loopEvalResult) bool {
	if !a.OK && b.OK {
		return false
	}
	if !a.GoalMet && b.GoalMet {
		return false
	}
	if a.P95MS > b.P95MS || a.Complexity.LOC > b.Complexity.LOC || a.Complexity.Abstractions > b.Complexity.Abstractions {
		return false
	}
	strict := (a.OK && !b.OK) ||
		(a.GoalMet && !b.GoalMet) ||
		a.P95MS < b.P95MS ||
		a.Complexity.LOC < b.Complexity.LOC ||
		a.Complexity.Abstractions < b.Complexity.Abstractions
	return strict
}

func paretoFrontier(cands []loopCandidate) []loopCandidate {
	var valid []loopCandidate
	for _, c := range cands {
		if c.Eval.OK && !c.Eval.VerifierTampered {
			valid = append(valid, c)
		}
	}
	var front []loopCandidate
	for i, a := range valid {
		dominated := false
		for j, b := range valid {
			if i == j {
				continue
			}
			if dominates(b.Eval, a.Eval) {
				dominated = true
				break
			}
		}
		if !dominated {
			front = append(front, a)
		}
	}
	sort.Slice(front, func(i, j int) bool { return front[i].Eval.P95MS < front[j].Eval.P95MS })
	return front
}

func findCandidate(st loopState, id string) (loopCandidate, bool) {
	for _, c := range st.Candidates {
		if c.ID == id {
			return c, true
		}
	}
	return loopCandidate{}, false
}

func findBestCandidate(st loopState) loopCandidate {
	if c, ok := findCandidate(st, st.BestID); ok {
		return c
	}
	if len(st.Candidates) > 0 {
		return st.Candidates[0]
	}
	return loopCandidate{}
}

func buildStagePrompt(stage string, st loopState, best loopCandidate, targetMS float64, iter int) string {
	switch stage {
	case "adapt":
		return fmt.Sprintf("Loop %s iter %d (Stage 2 adapt): Make plugin %s pass all locked Go tests and satisfy %s (current ok=%v p95=%.2fms loc=%d abstractions=%d). Do NOT edit locked verifier files: %s.",
			st.ID, iter, st.Plugin, st.Metric.Raw, best.Eval.OK, best.Eval.P95MS, best.Eval.Complexity.LOC, best.Eval.Complexity.Abstractions, strings.Join(st.VerifierFiles, ", "))
	case "simplify":
		return fmt.Sprintf("Loop %s iter %d (Stage 3 simplify): Reduce LOC (%d) and type/interface abstractions (%d) in plugin %s without breaking locked tests or exceeding p95=%.2fms. Do NOT edit locked verifier files.",
			st.ID, iter, best.Eval.Complexity.LOC, best.Eval.Complexity.Abstractions, st.Plugin, best.Eval.P95MS)
	case "speed":
		return fmt.Sprintf("Loop %s iter %d (Stage 4 speed): Reduce wall-clock latency in plugin %s from p95=%.2fms toward <=%.2fms without adding abstractions (%d) or editing locked verifier files.",
			st.ID, iter, st.Plugin, best.Eval.P95MS, targetMS, best.Eval.Complexity.Abstractions)
	default:
		return fmt.Sprintf("Loop %s iter %d (%s): Optimize plugin %s toward %s.", st.ID, iter, stage, st.Plugin, st.Metric.Raw)
	}
}

func gitHeadSHA(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitDiffSHA256(dir string) string {
	out, err := exec.Command("git", "-C", dir, "diff").Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return ""
	}
	sum := sha256.Sum256(out)
	return hex.EncodeToString(sum[:])
}

func revertWorkingTree(dir string) {
	_ = exec.Command("git", "-C", dir, "checkout", "--", ".").Run()
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
