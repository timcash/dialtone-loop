package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

func earthHubURL() string {
	hub := strings.TrimRight(strings.TrimSpace(os.Getenv("DIALTONE_EARTH_URL")), "/")
	if hub == "" {
		return "https://dialtone.earth"
	}
	return hub
}

func defaultLoopChannel() string {
	ch := strings.TrimSpace(os.Getenv("DIALTONE_CHANNEL"))
	if ch == "" {
		return "metal"
	}
	return ch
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
	hub := earthHubURL()
	channel := defaultLoopChannel()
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

func runLoopPlan(args []string, stdout, stderr io.Writer) int {
	var goalID, title, summary, kind, status, channel, stepsRaw, reposRaw, parentID string
	asJSON := false
	kind = "plan"
	status = "open"
	channel = defaultLoopChannel()

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--goal":
			if i+1 < len(args) {
				i++
				goalID = args[i]
			}
		case "--title":
			if i+1 < len(args) {
				i++
				title = args[i]
			}
		case "--summary":
			if i+1 < len(args) {
				i++
				summary = args[i]
			}
		case "--kind":
			if i+1 < len(args) {
				i++
				kind = args[i]
			}
		case "--status":
			if i+1 < len(args) {
				i++
				status = args[i]
			}
		case "--channel":
			if i+1 < len(args) {
				i++
				channel = args[i]
			}
		case "--steps":
			if i+1 < len(args) {
				i++
				stepsRaw = args[i]
			}
		case "--repos":
			if i+1 < len(args) {
				i++
				reposRaw = args[i]
			}
		case "--parent":
			if i+1 < len(args) {
				i++
				parentID = args[i]
			}
		case "--json":
			asJSON = true
		default:
			if !strings.HasPrefix(a, "-") && goalID == "" {
				goalID = a
			}
		}
	}

	if strings.TrimSpace(title) == "" && strings.TrimSpace(summary) == "" {
		_, _ = fmt.Fprintln(stderr, "dialtone loop plan: --title or --summary is required")
		return 2
	}
	tok := loadEarthSyncToken()
	if tok == "" {
		_, _ = fmt.Fprintln(stderr, "dialtone loop plan: missing dialtone.earth token (~/.config-dialtone-earth/token or DIALTONE_EARTH_TOKEN)")
		return 1
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "cli"
	}
	payload := map[string]any{
		"kind":      kind,
		"status":    status,
		"title":     title,
		"summary":   summary,
		"host":      host,
		"transport": "cli",
	}
	if goalID != "" {
		payload["goal_id"] = goalID
	}
	if parentID != "" {
		payload["parent_id"] = parentID
	}
	if stepsRaw != "" {
		var steps []string
		for _, s := range strings.Split(stepsRaw, ";") {
			if t := strings.TrimSpace(s); t != "" {
				steps = append(steps, t)
			}
		}
		if len(steps) > 0 {
			payload["steps"] = steps
		}
	}
	if reposRaw != "" {
		var repos []string
		for _, r := range strings.Split(reposRaw, ",") {
			if t := strings.TrimSpace(r); t != "" {
				repos = append(repos, t)
			}
		}
		if len(repos) > 0 {
			payload["target_repos"] = repos
		}
	}

	body, _ := json.Marshal(payload)
	endpoint := earthHubURL() + "/api/channels/" + url.PathEscape(channel) + "/loops/coordinate"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plan: %v\n", err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "dialtone-loop/0.1")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plan: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plan: HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(raw)))
		return 1
	}
	if asJSON {
		_, _ = fmt.Fprintln(stdout, strings.TrimSpace(string(raw)))
		return 0
	}
	var parsed struct {
		Entry struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
			Role   string `json:"role"`
			Title  string `json:"title"`
		} `json:"entry"`
	}
	_ = json.Unmarshal(raw, &parsed)
	_, _ = fmt.Fprintf(stdout, "Recorded [%s] %s (%s/%s): %s\n", parsed.Entry.Role, parsed.Entry.ID, parsed.Entry.Kind, parsed.Entry.Status, parsed.Entry.Title)
	return 0
}

func runLoopPlans(args []string, stdout, stderr io.Writer) int {
	var goalID, kind, status, channel string
	limit := "30"
	asJSON := false
	channel = defaultLoopChannel()

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--goal":
			if i+1 < len(args) {
				i++
				goalID = args[i]
			}
		case "--kind":
			if i+1 < len(args) {
				i++
				kind = args[i]
			}
		case "--status":
			if i+1 < len(args) {
				i++
				status = args[i]
			}
		case "--channel":
			if i+1 < len(args) {
				i++
				channel = args[i]
			}
		case "--limit":
			if i+1 < len(args) {
				i++
				limit = args[i]
			}
		case "--json":
			asJSON = true
		}
	}

	tok := loadEarthSyncToken()
	if tok == "" {
		_, _ = fmt.Fprintln(stderr, "dialtone loop plans: missing dialtone.earth token (~/.config-dialtone-earth/token or DIALTONE_EARTH_TOKEN)")
		return 1
	}
	q := url.Values{}
	q.Set("limit", limit)
	if goalID != "" {
		q.Set("goal", goalID)
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	if status != "" {
		q.Set("status", status)
	}
	endpoint := earthHubURL() + "/api/channels/" + url.PathEscape(channel) + "/loops/coordinate?" + q.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plans: %v\n", err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", "dialtone-loop/0.1")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plans: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		_, _ = fmt.Fprintf(stderr, "dialtone loop plans: HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(raw)))
		return 1
	}
	if asJSON {
		_, _ = fmt.Fprintln(stdout, strings.TrimSpace(string(raw)))
		return 0
	}
	var parsed struct {
		Entries []struct {
			ID      string `json:"id"`
			TS      string `json:"ts"`
			Role    string `json:"role"`
			Kind    string `json:"kind"`
			Status  string `json:"status"`
			Actor   string `json:"actor"`
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"entries"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if len(parsed.Entries) == 0 {
		_, _ = fmt.Fprintf(stdout, "No loop coordination entries on #%s yet.\n", channel)
		return 0
	}
	for _, e := range parsed.Entries {
		_, _ = fmt.Fprintf(stdout, "%s  [%s]  %s/%s  %s  %s — %s\n", e.TS, strings.ToUpper(e.Role), e.Kind, e.Status, e.Actor, e.Title, e.Summary)
	}
	return 0
}
