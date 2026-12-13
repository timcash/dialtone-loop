package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	pluginName    = "loop"
	pluginVersion = "0.1.0"
	pluginRuntime = "go"
)

var (
	buildTargets = []string{
		"darwin/arm64",
		"linux/amd64",
		"linux/arm64",
		"windows/amd64",
	}
	verifierFiles = []string{
		"cli_test.go",
		"selftest.go",
	}
)

const usageText = `usage: dialtone loop <command> [flags]

6-stage recursive self-improvement (RSI) loop commands:
  init <id> --plugin <name> --repo <dir> --metric "<key><=target>" [--node <peer>] [--runs N]
                           Stage 1: lock Go verifier SHA-256 and record baseline metrics
  plan [<goal-id>] --title "<t>" --summary "<s>" [--kind plan|proposal|research|review|claim|handoff|note] [--status open|claimed|ready_for_exec] [--steps "a;b"] [--repos "r1,r2"] [--channel metal] [--json]
                           Write a structured plan/claim/review into the shared loop coordination system
  plans [--goal <id>] [--kind <k>] [--status <s>] [--channel metal] [--limit 30] [--json]
                           Read the shared loop coordination feed (plans, claims, handoffs)
  check <id> [--node <peer>] [--runs N] [--record <cand>] [--json]
                           Stage 1: verify locked test hash, run verifier, measure p50/p95 & LOC
  adapt <id> [--nodes n1,n2] [--models claude,codex,agy,grok] [--max-iters N] [--dry-run] [--json]
                           Stage 2: adapt code and hardware via dialtone agent until tests pass
  simplify <id> [--models claude] [--max-iters N] [--dry-run] [--json]
                           Stage 3: reduce LOC and abstractions with regression lock
  speed <id> [--target-ms 40] [--runs 5] [--max-iters N] [--dry-run] [--json]
                           Stage 4: reduce wall-clock p50/p95 latency under locked verifier
  research <id> --query "<topic>" [--record "<title>" --summary "<text>" --source "<url>"] [--json]
                           Stage 5: search literature/web for novel methods and record hypotheses
  compare <id> <cand-a> <cand-b> [--json]
                           Stage 6: compare two candidates head-to-head and check Pareto dominance
  archive <id> [--pareto] [--json]
                           Inspect all archive candidates or the non-dominated Pareto frontier
  promote <id> <cand> [--dry-run] [--json]
                           Print human-approved build/install/test steps for a passing candidate
  prompt [--stage all|plan|adapt|simplify|speed|research]
                           Print the built-in RSI agent system prompt

Standard plugin commands:
  status [--json]          Print plugin identity and runtime state
  test [--json] [--offline] [--runs N] [--api <url>]
                           Run Mode B hermetic self-test (dialtone.plugin.test.v1 + metrics)
  doctor [--json] [--api <url>]
                           Check daemon verification and env isolation
  auth <status|help>       Provider-neutral non-secret auth status
  version                  Print plugin name and version
  help                     Show this help

Repo dev commands (./loop.sh <command>):
  install | lint | format | build [--all] | deploy --local | share | test [--repo] | clean
`

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprint(stdout, usageText)
		return 0
	}
	switch args[0] {
	case "version", "--version", "-V":
		_, _ = fmt.Fprintf(stdout, "dialtone %s %s\n", pluginName, pluginVersion)
		return 0
	case "init":
		return runLoopInit(args[1:], stdout, stderr)
	case "plan", "coordinate":
		return runLoopPlan(args[1:], stdout, stderr)
	case "plans", "coordination":
		return runLoopPlans(args[1:], stdout, stderr)
	case "check":
		return runLoopCheck(args[1:], stdout, stderr)
	case "adapt":
		return runLoopStageDispatch("adapt", args[1:], stdout, stderr)
	case "simplify":
		return runLoopStageDispatch("simplify", args[1:], stdout, stderr)
	case "speed":
		return runLoopStageDispatch("speed", args[1:], stdout, stderr)
	case "research":
		return runLoopResearch(args[1:], stdout, stderr)
	case "compare":
		return runLoopCompare(args[1:], stdout, stderr)
	case "archive":
		return runLoopArchive(args[1:], stdout, stderr)
	case "promote":
		return runLoopPromote(args[1:], stdout, stderr)
	case "prompt":
		return runPrompt(args[1:], stdout, stderr)
	case "auth":
		return runAuth(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "test":
		return dispatchTest(args[1:], stdout, stderr)
	case "install":
		return runRepoInstall(stdout, stderr)
	case "lint":
		return runRepoLint(stdout, stderr)
	case "format":
		return runRepoFormat(stdout, stderr)
	case "build":
		return runRepoBuild(args[1:], stdout, stderr)
	case "deploy":
		return runRepoDeploy(args[1:], stdout, stderr)
	case "share":
		return runRepoShare(stdout, stderr)
	case "clean":
		return runRepoClean(stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "dialtone %s: unknown command %q\n\n%s", pluginName, args[0], usageText)
		return 2
	}
}

func dispatchTest(args []string, stdout, stderr io.Writer) int {
	if os.Getenv("DIALTONE_PLUGIN_NAME") != "" {
		return runSelfTest(args, stdout, stderr)
	}
	wantRepo, wantSelf := false, false
	for _, a := range args {
		switch a {
		case "--repo", "--list", "--filter":
			wantRepo = true
		case "--self", "--offline", "--api", "--runs", "--json":
			wantSelf = true
		}
		if strings.HasPrefix(a, "--filter=") {
			wantRepo = true
		}
		if strings.HasPrefix(a, "--api=") || strings.HasPrefix(a, "--runs=") {
			wantSelf = true
		}
	}
	if wantSelf && !wantRepo {
		return runSelfTest(args, stdout, stderr)
	}
	if wantRepo {
		return runRepoTests(args, stdout, stderr)
	}
	if _, err := findRepoRoot(); err == nil {
		return runRepoTests(args, stdout, stderr)
	}
	return runSelfTest(args, stdout, stderr)
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "cli.go")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("not inside a plugin repository")
		}
		dir = parent
	}
}

func runRepoInstall(stdout, stderr io.Writer) int {
	root, err := findRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	cmd := exec.Command("go", "mod", "download")
	cmd.Dir = root
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return 1
	}
	return 0
}

func runRepoFormat(stdout, stderr io.Writer) int {
	root, err := findRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	cmd := exec.Command("gofmt", "-w", ".")
	cmd.Dir = root
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return 1
	}
	return 0
}

func runRepoLint(stdout, stderr io.Writer) int {
	root, err := findRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	out, err := exec.Command("gofmt", "-l", root).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		_, _ = fmt.Fprintf(stderr, "gofmt failed: %s\n", string(out))
		return 1
	}
	vet := exec.Command("go", "vet", "./...")
	vet.Dir = root
	vet.Stdout = stdout
	vet.Stderr = stderr
	if err := vet.Run(); err != nil {
		return 1
	}
	comp, err := measureRepoComplexity(root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "complexity check failed: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "lint passed (loc=%d files=%d abstractions=%d)\n", comp.LOC, comp.Files, comp.Abstractions)
	return 0
}

func runRepoBuild(args []string, stdout, stderr io.Writer) int {
	root, err := findRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	buildAll := false
	for _, a := range args {
		if a == "--all" {
			buildAll = true
		}
	}
	targets := []string{runtime.GOOS + "/" + runtime.GOARCH}
	if buildAll {
		targets = buildTargets
	}
	outDir := filepath.Join(root, "dist")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return 1
	}
	for _, t := range targets {
		parts := strings.Split(t, "/")
		if len(parts) != 2 {
			return 1
		}
		ext := ""
		if parts[0] == "windows" {
			ext = ".exe"
		}
		binName := fmt.Sprintf("dialtone-%s-%s-%s%s", pluginName, parts[0], parts[1], ext)
		binPath := filepath.Join(outDir, binName)
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", binPath, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+parts[0], "GOARCH="+parts[1])
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			return 1
		}
		sum, err := sha256File(binPath)
		if err != nil {
			return 1
		}
		_ = os.WriteFile(binPath+".sha256", []byte(fmt.Sprintf("%s  %s\n", sum, binName)), 0o644)
		_, _ = fmt.Fprintf(stdout, "built %s (sha256:%s)\n", binName, sum)
	}
	return 0
}

func runRepoDeploy(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "--local" {
		_, _ = fmt.Fprintln(stderr, "usage: deploy --local")
		return 2
	}
	if code := runRepoBuild(nil, stdout, stderr); code != 0 {
		return code
	}
	root, err := findRepoRoot()
	if err != nil {
		return 1
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	binPath := filepath.Join(root, "dist", fmt.Sprintf("dialtone-%s-%s-%s%s", pluginName, runtime.GOOS, runtime.GOARCH, ext))
	cmd := exec.Command(dialtoneBinPath(), "plugin", "install", pluginName, "--file", binPath)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return 1
	}
	return 0
}

func runRepoShare(stdout, stderr io.Writer) int {
	cmd := exec.Command(dialtoneBinPath(), "plugin", "share", pluginName)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return 1
	}
	return 0
}

func runRepoClean(stdout, stderr io.Writer) int {
	root, err := findRepoRoot()
	if err != nil {
		return 1
	}
	if err := os.RemoveAll(filepath.Join(root, "dist")); err != nil {
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "removed dist/ (logs/ retained)")
	return 0
}

func dialtoneBinPath() string {
	home, _ := os.UserHomeDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if home != "" {
		cand := filepath.Join(home, ".dialtone", "bin", "dialtone"+ext)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "dialtone"
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
