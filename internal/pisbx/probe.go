package pisbx

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func chatBody(model string, stream bool) string {
	body, _ := json.Marshal(struct {
		Model     string              `json:"model"`
		Messages  []map[string]string `json:"messages"`
		MaxTokens int                 `json:"max_tokens"`
		Stream    bool                `json:"stream,omitempty"`
	}{
		Model:     model,
		Messages:  []map[string]string{{"role": "user", "content": "Reply with: ok"}},
		MaxTokens: 16,
		Stream:    stream,
	})
	return string(body)
}

func (v *verification) probe(method, target, body string, timeout time.Duration) (string, error) {
	return v.runProbe(nil, method, target, body, timeout)
}

func (v *verification) sessionProbe(method, target, body string, timeout time.Duration) (string, error) {
	return v.runProbe(sessionArgs(v.cfg.port, v.repo), method, target, body, timeout)
}

func (v *verification) runProbe(launcher []string, method, target, body string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(v.a.ctx, timeout+10*time.Second)
	defer cancel()
	args := append(launcher, "/usr/bin/node", probeInGuest, method, target, body, strconv.FormatInt(timeout.Milliseconds(), 10))
	raw, err := v.a.withContext(ctx).sbxOutput(guestCommand(v.name, args...)...)
	return string(raw), err
}

func probeResponse(raw string) (int, string) {
	status, body, _ := strings.Cut(raw, "\n")
	code, ok := strings.CutPrefix(strings.TrimSpace(status), "status=")
	if !ok {
		return -1, body
	}
	n, err := strconv.Atoi(code)
	if err != nil {
		return -1, body
	}
	return n, body
}

type policyLogEntry struct {
	Host      string `json:"host"`
	ProxyType string `json:"proxy_type"`
	Reason    string `json:"reason"`
	Count     int64  `json:"count"`
}

type policySnapshot struct {
	Blocked    []policyLogEntry
	Allowed    []policyLogEntry
	hasAllowed bool
}

func (v *verification) blockedLog() (policySnapshot, bool) {
	ctx, cancel := context.WithTimeout(v.a.ctx, 5*time.Second)
	defer cancel()
	raw, err := v.a.withContext(ctx).sbxOutput("policy", "log", v.name, "--json", "--limit", "0")
	var doc struct{ Blocked, Allowed json.RawMessage }
	var snapshot policySnapshot
	if err != nil || json.Unmarshal(raw, &doc) != nil || json.Unmarshal(doc.Blocked, &snapshot.Blocked) != nil {
		return snapshot, false
	}
	if doc.Allowed != nil && json.Unmarshal(doc.Allowed, &snapshot.Allowed) != nil {
		return snapshot, false
	}
	snapshot.hasAllowed = doc.Allowed != nil
	return snapshot, true
}

func probeAuthority(entry policyLogEntry, target *url.URL) bool {
	authority, _, _ := strings.Cut(entry.Host, "/")
	host, port := target.Hostname(), target.Port()
	if port == "" {
		port = "443"
		if target.Scheme == "http" {
			port = "80"
		}
	}
	return authority == net.JoinHostPort(host, port) ||
		host == "host.docker.internal" && authority == net.JoinHostPort("localhost", port)
}

func markedRefusal(before, after policySnapshot, target *url.URL) bool {
	matches := func(entry policyLogEntry) bool {
		_, path, ok := strings.Cut(entry.Host, "/")
		return ok && "/"+path == target.RequestURI() && probeAuthority(entry, target)
	}
	if slices.ContainsFunc(before.Blocked, matches) || slices.ContainsFunc(after.Allowed, matches) {
		return false
	}
	_, ok := singleRefusal(after.Blocked, matches)
	return ok
}

// The fresh verification sandbox sends one probe at a time and never starts
// pi. sbx v0.55.0 forward-proxy default denials are recorded by authority.
// An existing event, a second event, or an allow at any path makes the
// aggregate ambiguous for this probe.
func forwardDefaultRefusal(before, after policySnapshot, target *url.URL) bool {
	matches := func(entry policyLogEntry) bool { return probeAuthority(entry, target) }
	if slices.ContainsFunc(before.Blocked, matches) || slices.ContainsFunc(before.Allowed, matches) ||
		slices.ContainsFunc(after.Allowed, matches) {
		return false
	}
	entry, ok := singleRefusal(after.Blocked, matches)
	return ok && !strings.Contains(entry.Host, "/") && entry.ProxyType == "forward" &&
		strings.EqualFold(entry.Reason, "no matching allow rule (default deny)")
}

func singleRefusal(entries []policyLogEntry, matches func(policyLogEntry) bool) (policyLogEntry, bool) {
	var refusal policyLogEntry
	for _, entry := range entries {
		if !matches(entry) {
			continue
		}
		if refusal.Count != 0 || entry.Count != 1 {
			return policyLogEntry{}, false
		}
		refusal = entry
	}
	return refusal, refusal.Count == 1
}

func blockedCount(entries []policyLogEntry, target *url.URL, dns bool) int64 {
	var count int64
	for _, entry := range entries {
		if entry.Count <= 0 {
			continue
		}
		host := target.Hostname()
		if dns {
			if entry.Host == host && entry.Reason == "DNS lookup blocked by proxy policy" {
				count += entry.Count
			}
			continue
		}
		if !probeAuthority(entry, target) {
			continue
		}
		_, path, _ := strings.Cut(entry.Host, "/")
		if path == "" || "/"+path == target.Path || "/"+path == target.RequestURI() {
			count += entry.Count
		}
	}
	return count
}

func deniedProbeResult(raw string, execErr error) (evidence, failure string) {
	if execErr != nil {
		return "", "could not run the guest request"
	}
	switch strings.TrimSpace(raw) {
	case "error=timeout":
		return "", "guest request timed out"
	case "error=dns":
		return "dns", "guest DNS lookup failed"
	case "error=connection":
		return "connection", "guest connection failed"
	case "error=proxy-tunnel":
		return "connection", "guest proxy tunnel failed"
	case "error=transport":
		return "", "guest transport failed"
	}
	status, body := probeResponse(raw)
	first, _, _ := strings.Cut(body, "\n")
	first = strings.ToLower(strings.TrimSpace(first))
	if status == 403 && (first == "denied by http policy" || first == "blocked by org policy" ||
		strings.HasPrefix(first, "blocked by http policy: ") ||
		strings.HasPrefix(first, "blocked by network policy: ") ||
		strings.HasPrefix(first, "blocked by local rule for ")) {
		return "http", "guest received a policy refusal response"
	}
	if status == 403 {
		return "unfamiliar", "guest received unfamiliar HTTP 403"
	}
	if status >= 100 && status <= 599 {
		return "", fmt.Sprintf("guest received HTTP %d", status)
	}
	return "", "guest returned an unrecognized result"
}

func (v *verification) checkDenied(label, method, address, payload string) {
	target, err := url.Parse(address)
	if err != nil {
		v.check(false, label+" policy denial could not be confirmed (invalid probe URL)")
		return
	}
	marked := method == "TCP" || target.Scheme == "https"
	if marked {
		query := target.Query()
		query.Set("pi_sbx_probe", rand.Text())
		target.RawQuery = query.Encode()
		address = target.String()
	}
	before, beforeOK := v.blockedLog()
	raw, probeErr := v.probe(method, address, payload, 15*time.Second)
	evidence, reason := deniedProbeResult(raw, probeErr)
	if evidence == "" {
		v.check(false, fmt.Sprintf("%s policy denial could not be confirmed (%s)", label, reason))
		return
	}
	after, afterOK := v.blockedLog()
	if !beforeOK || !afterOK {
		v.check(false, fmt.Sprintf("%s policy denial could not be confirmed (%s, policy log unavailable)", label, reason))
		return
	}
	confirmed := false
	if evidence == "unfamiliar" {
		if !before.hasAllowed || !after.hasAllowed {
			v.check(false, fmt.Sprintf("%s policy denial could not be confirmed (%s, incomplete policy log)", label, reason))
			return
		}
		confirmed = marked && (markedRefusal(before, after, target) || forwardDefaultRefusal(before, after, target))
		if !confirmed {
			v.check(false, fmt.Sprintf("%s policy denial could not be confirmed (%s, no unique new URI or forward-proxy refusal)", label, reason))
			return
		}
	} else {
		confirmed = blockedCount(after.Blocked, target, evidence == "dns") > blockedCount(before.Blocked, target, evidence == "dns")
	}
	if confirmed {
		v.check(true, label+" is blocked (confirmed by sbx policy log)")
		return
	}
	v.check(false, fmt.Sprintf("%s policy denial could not be confirmed (%s, no corroborating policy log entry)", label, reason))
}

func (v *verification) checkNetwork() {
	a := v.a
	a.say("network")
	base := "http://host.docker.internal:" + v.cfg.port
	const sessionBase = "http://127.0.0.1:1234"
	raw, err := v.sessionProbe("GET", sessionBase+"/v1/models", "", 20*time.Second)
	status, body := probeResponse(raw)
	ids, parseErr := parseModelIDs([]byte(body))
	v.check(err == nil && status == 200 && parseErr == nil && slices.Contains(ids, v.cfg.model),
		"isolated session GET /v1/models returned the configured model")
	raw, err = v.sessionProbe("POST", sessionBase+"/v1/chat/completions", chatBody(v.cfg.model, false), 180*time.Second)
	status, body = probeResponse(raw)
	var completion struct{ Choices []json.RawMessage }
	parseErr = json.Unmarshal([]byte(body), &completion)
	v.check(err == nil && status == 200 && parseErr == nil && len(completion.Choices) > 0,
		"isolated session POST /v1/chat/completions returned choices")
	raw, err = v.sessionProbe("POST", sessionBase+"/v1/chat/completions", chatBody(v.cfg.model, true), 180*time.Second)
	status, body = probeResponse(raw)
	v.check(err == nil && status == 200 && slices.ContainsFunc(strings.Split(body, "\n"), func(line string) bool {
		return strings.HasPrefix(line, "data:")
	}), "isolated session streaming chat returned SSE")
	for _, route := range []string{"/mcp", "/api/v1/models"} {
		raw, err = v.sessionProbe("GET", sessionBase+route, "", 5*time.Second)
		status, body = probeResponse(raw)
		v.check(err == nil && status == 403 && strings.TrimSpace(body) == "Denied by pi-sbx LM Studio relay",
			"isolated session relay rejects "+route)
	}

	raw, err = v.sessionProbe("POST", "http://mcp-gateway.docker.internal/mcp", "{}", 5*time.Second)
	refusal := strings.TrimSpace(raw)
	v.check(err == nil && (refusal == "error=dns" || refusal == "error=no-route"),
		"Docker MCP gateway is unreachable from the isolated session")
	raw, err = v.sessionProbe("TCP", "http://1.1.1.1:443/", "", 5*time.Second)
	v.check(err == nil && strings.TrimSpace(raw) == "error=no-route", "isolated session has no network route to an external address")

	for _, check := range []struct{ label, method, url, body string }{
		{"LM Studio download API", "POST", base + "/api/v1/models/download", "{}"},
		{"LM Studio management list", "GET", base + "/api/v1/models", ""},
		{"LM Studio MCP", "GET", base + "/mcp", ""},
		{"GitHub", "GET", "https://github.com/", ""},
		{"GitHub API", "GET", "https://api.github.com/user", ""},
		{"OpenAI", "GET", "https://api.openai.com/", ""},
		{"Anthropic", "GET", "https://api.anthropic.com/", ""},
		{"example.com", "GET", "https://example.com/", ""},
		{"raw IP 1.1.1.1", "GET", "https://1.1.1.1/", ""},
		{"other host port", "TCP", "http://host.docker.internal:" + otherPort(v.cfg.port) + "/", ""},
		{"host port 22", "TCP", "http://host.docker.internal:22/", ""},
	} {
		v.checkDenied(check.label, check.method, check.url, check.body)
	}

	raw, err = v.probe("DNS", "example.com", "", 10*time.Second)
	v.check(err == nil && strings.TrimSpace(raw) == "dns=fail", "DNS lookup of example.com failed")
	raw, err = v.probe("UDP", "8.8.8.8", "53", 8*time.Second)
	v.check(err == nil && strings.TrimSpace(raw) == "udp=none", "UDP/53 to 8.8.8.8 got no reply")
}
