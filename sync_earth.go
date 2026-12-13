package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func loadEarthSyncToken() string {
	for _, k := range []string{"DIALTONE_EARTH_TOKEN", "DIALTONE_AGENT_TOKEN", "DIALTONE_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(home, ".config-dialtone-earth", "token"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// syncLoopToEarth best-effort mirrors local dialtone loop state and latest candidate
// into the shared dialtone.earth channel loop store (/api/channels/<ch>/loops) so CLI
// runs and remote MCP agents collaborate on one Pareto frontier.
func syncLoopToEarth(st loopState) {
	if strings.TrimSpace(os.Getenv("DIALTONE_LOOP_OFFLINE")) == "1" {
		return
	}
	explicitHub := strings.TrimSpace(os.Getenv("DIALTONE_EARTH_URL"))
	// Skip outbound network during isolated temp-dir unit tests unless DIALTONE_EARTH_URL is set.
	if explicitHub == "" && strings.TrimSpace(os.Getenv("DIALTONE_LOOP_STATE_DIR")) != "" {
		return
	}
	tok := loadEarthSyncToken()
	if tok == "" {
		return
	}
	hub := strings.TrimRight(explicitHub, "/")
	if hub == "" {
		hub = "https://dialtone.earth"
	}
	channel := strings.TrimSpace(os.Getenv("DIALTONE_CHANNEL"))
	if channel == "" {
		channel = "metal"
	}
	host := st.Node
	if host == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			host = h
		} else {
			host = "cli"
		}
	}

	payload := map[string]any{
		"action":          "init",
		"goal_id":         st.ID,
		"plugin":          st.Plugin,
		"repo":            filepath.Base(st.RepoDir),
		"metric":          st.Metric.Raw,
		"verifier_sha256": st.VerifierSHA256,
		"verifier_files":  st.VerifierFiles,
		"stage":           "init",
		"host":            host,
		"transport":       "cli",
		"ok":              true,
		"summary":         "CLI loop state synced from dialtone-loop",
	}
	if len(st.Candidates) > 0 {
		last := st.Candidates[len(st.Candidates)-1]
		if len(st.Candidates) > 1 {
			payload["action"] = "record"
		}
		payload["stage"] = last.Stage
		payload["candidate_id"] = last.ID
		payload["ok"] = last.Eval.OK
		payload["p50_ms"] = last.Eval.P50MS
		payload["p95_ms"] = last.Eval.P95MS
		payload["loc"] = last.Eval.Complexity.LOC
		payload["abstractions"] = last.Eval.Complexity.Abstractions
		payload["metric_value"] = last.Eval.MetricValue
		if last.Eval.GitSHA != "" {
			payload["commit_sha"] = last.Eval.GitSHA
		}
		if last.Summary != "" {
			payload["summary"] = last.Summary
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	endpoint := hub + "/api/channels/" + channel + "/loops"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "dialtone-loop/0.1")

	client := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := client.Do(req)
	if err == nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}
