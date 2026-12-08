package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type complexityMetrics struct {
	LOC          int `json:"loc"`
	Files        int `json:"files"`
	Abstractions int `json:"abstractions"`
}

// measureRepoComplexity parses non-test Go files via go/ast to compute
// deterministic LOC, file count, and type/interface abstraction count.
func measureRepoComplexity(dir string) (complexityMetrics, error) {
	var m complexityMetrics
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == "dist" || base == "logs" || base == "node_modules" || base == "target" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		m.Files++
		for _, line := range strings.Split(string(raw), "\n") {
			t := strings.TrimSpace(line)
			if t != "" && !strings.HasPrefix(t, "//") {
				m.LOC++
			}
		}
		fileAST, err := parser.ParseFile(fset, path, raw, 0)
		if err != nil {
			return err
		}
		for _, decl := range fileAST.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					m.Abstractions++
					if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
						m.Abstractions++
					}
				}
			}
		}
		return nil
	})
	return m, err
}

// discoverVerifierFiles finds Go test files (*_test.go and selftest.go) in dir.
func discoverVerifierFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == "dist" || base == "logs" || base == "node_modules" || base == "target" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, "_test.go") || name == "selftest.go" {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// hashVerifierFiles computes a deterministic combined SHA-256 over the locked
// verifier source files so tampering is caught fail-closed.
func hashVerifierFiles(dir string, relFiles []string) (string, error) {
	if len(relFiles) == 0 {
		return "", fmt.Errorf("verifier file list is empty")
	}
	sorted := append([]string(nil), relFiles...)
	sort.Strings(sorted)
	h := sha256.New()
	for _, rel := range sorted {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			return "", fmt.Errorf("read locked verifier %s: %w", rel, err)
		}
		_, _ = io.WriteString(h, rel+"\x00")
		_, _ = h.Write(raw)
		_, _ = io.WriteString(h, "\x00")
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

type metricConstraint struct {
	Key    string  `json:"key"`
	Op     string  `json:"op"`
	Target float64 `json:"target"`
	Raw    string  `json:"raw"`
}

func parseMetricConstraint(expr string) (metricConstraint, error) {
	s := strings.TrimSpace(expr)
	for _, op := range []string{"<=", ">=", "==", "<", ">"} {
		if idx := strings.Index(s, op); idx > 0 {
			key := strings.TrimSpace(s[:idx])
			valStr := strings.TrimSpace(s[idx+len(op):])
			v, err := strconv.ParseFloat(valStr, 64)
			if err != nil {
				return metricConstraint{}, fmt.Errorf("invalid metric target in %q: %w", expr, err)
			}
			if key == "" {
				return metricConstraint{}, fmt.Errorf("missing metric key in %q", expr)
			}
			return metricConstraint{Key: key, Op: op, Target: v, Raw: s}, nil
		}
	}
	return metricConstraint{}, fmt.Errorf("metric %q must use <=, >=, <, >, or == (example: p95_ms<=40)", expr)
}

func (c metricConstraint) evaluate(value float64) bool {
	switch c.Op {
	case "<=":
		return value <= c.Target
	case "<":
		return value < c.Target
	case ">=":
		return value >= c.Target
	case ">":
		return value > c.Target
	case "==":
		return value == c.Target
	default:
		return false
	}
}

func percentilesMS(samples []float64) (float64, float64) {
	if len(samples) == 0 {
		return 0, 0
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	p50 := cp[(len(cp)-1)*50/100]
	p95 := cp[(len(cp)-1)*95/100]
	return round3(p50), round3(p95)
}

func round3(v float64) float64 {
	return float64(int64(v*1000+0.5)) / 1000.0
}
