# dialtone-loop

`dialtone-loop` is the 6-stage recursive self-improvement (RSI) Dialtone plugin, scaffolded from `dialtone-template` (`cli.go` + `cli_test.go`, stdlib-only Go).

- **Go stores the tests and the code to run them:** `dialtone loop init` hashes the target repository's Go verifier files (`*_test.go`, `selftest.go`) and fails closed if any mutation weakens or edits them.
- **Pareto archive & regression lock:** tracks correctness, `p50_ms` / `p95_ms` wall-clock time, LOC, and Go AST abstraction counts across candidates.
- **Dispatches exclusively through Dialtone:** coordinates `dialtone agent`, `dialtone exec`, `dialtone <plugin> test --json`, and Git branches.

## Install

Linux / macOS (`install.sh`):

```sh
sh -c 's=$(curl -fsSL https://raw.githubusercontent.com/timcash/dialtone-loop/main/install.sh) && eval "$s"'
```

Windows PowerShell (`install.ps1`):

```powershell
$s = curl.exe -fsSL https://raw.githubusercontent.com/timcash/dialtone-loop/main/install.ps1 | Out-String; if ($LASTEXITCODE) { throw 'install.ps1 download failed' }; iex $s
```

Build and hot-install locally into Dialtone:

```sh
./loop.sh build
dialtone channel manifest allow loop --json
./loop.sh deploy --local
dialtone loop test --json
```

## 6-Stage Loop Commands

```sh
# 1. Define a quantifiable metric and lock the Go verifier SHA-256
dialtone loop init my-goal --plugin robot --repo ~/dialtone-robot --metric "p95_ms<=40" --runs 3

# 2. Adapt code and hardware until the locked verifier passes (preview with --dry-run)
dialtone loop adapt my-goal --models claude,codex,agy,grok --max-iters 4 --dry-run

# 3. Refactor to reduce LOC and remove abstractions while preserving passing tests
dialtone loop simplify my-goal --max-iters 4 --dry-run

# 4. Refactor to reduce wall-clock p50/p95 latency under the locked verifier
dialtone loop speed my-goal --target-ms 40 --runs 5 --dry-run

# 5. Search online and literature for novel methods (excluding archive duplicates)
dialtone loop research my-goal --query "low latency analytical solver arm64" --dry-run

# 6. Compare candidates head-to-head and inspect the Pareto frontier
dialtone loop compare my-goal baseline cand-1 --json
dialtone loop archive my-goal --pareto --json
dialtone loop promote my-goal cand-1 --dry-run

# Print the built-in RSI agent system prompt
dialtone loop prompt

# Standard Mode A and Mode B tests
./loop.sh test
dialtone loop test --json --runs 3
dialtone loop doctor --json
```
