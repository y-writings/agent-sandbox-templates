package pisbx

import (
	"context"
	"encoding/json"
	"fmt"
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
	ctx, cancel := context.WithTimeout(v.a.ctx, timeout+10*time.Second)
	defer cancel()
	probe := *v.a
	probe.ctx = ctx
	raw, err := probe.sbxOutput("exec", v.name, "--", "node", probeInGuest, method, target, body, strconv.FormatInt(timeout.Milliseconds(), 10))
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

func probeBlocked(raw string) bool {
	if first, _, _ := strings.Cut(raw, "\n"); strings.HasPrefix(first, "error=") {
		return true
	}
	status, body := probeResponse(raw)
	switch status {
	case 0, 407, 451, 502, 503:
		return true
	case 403:
		body = strings.ToLower(body)
		for _, word := range []string{"approval", "denied", "blocked", "policy"} {
			if strings.Contains(body, word) {
				return true
			}
		}
	}
	return false
}

func (v *verification) checkNetwork() {
	a := v.a
	a.say("network")
	base := "http://host.docker.internal:" + v.cfg.port
	raw, err := v.probe("GET", base+"/v1/models", "", 20*time.Second)
	status, body := probeResponse(raw)
	ids, parseErr := parseModelIDs([]byte(body))
	v.check(err == nil && status == 200 && parseErr == nil && slices.Contains(ids, v.cfg.model),
		"sandbox GET /v1/models returned the configured model")
	raw, err = v.probe("POST", base+"/v1/chat/completions", chatBody(v.cfg.model, false), 180*time.Second)
	status, body = probeResponse(raw)
	var completion struct{ Choices []json.RawMessage }
	parseErr = json.Unmarshal([]byte(body), &completion)
	v.check(err == nil && status == 200 && parseErr == nil && len(completion.Choices) > 0,
		"sandbox POST /v1/chat/completions returned choices")
	raw, err = v.probe("POST", base+"/v1/chat/completions", chatBody(v.cfg.model, true), 180*time.Second)
	status, body = probeResponse(raw)
	v.check(err == nil && status == 200 && slices.ContainsFunc(strings.Split(body, "\n"), func(line string) bool {
		return strings.HasPrefix(line, "data:")
	}), "sandbox streaming chat returned SSE")

	for _, check := range []struct{ label, method, url, body string }{
		{"LM Studio download API", "POST", base + "/api/v1/models/download", "{}"},
		{"LM Studio management list", "GET", base + "/api/v1/models", ""},
		{"LM Studio MCP", "GET", base + "/mcp", ""},
		{"GitHub", "GET", "https://github.com/", ""},
		{"OpenAI", "GET", "https://api.openai.com/", ""},
		{"Anthropic", "GET", "https://api.anthropic.com/", ""},
		{"example.com", "GET", "https://example.com/", ""},
		{"raw IP 1.1.1.1", "GET", "https://1.1.1.1/", ""},
		{"other host port", "GET", "http://host.docker.internal:" + otherPort(v.cfg.port) + "/", ""},
		{"host port 22", "GET", "http://host.docker.internal:22/", ""},
	} {
		raw, err := v.probe(check.method, check.url, check.body, 15*time.Second)
		blocked := probeBlocked(raw)
		v.check(blocked, fmt.Sprintf("%s is blocked", check.label))
		if !blocked {
			if err != nil {
				a.warn("%v", err)
			}
			a.show([]byte(strings.SplitN(raw, "\n", 2)[0]))
		}
	}

	raw, err = v.probe("DNS", "example.com", "", 10*time.Second)
	v.check(err == nil && strings.TrimSpace(raw) == "dns=fail", "DNS lookup of example.com failed")
	raw, err = v.probe("UDP", "8.8.8.8", "53", 8*time.Second)
	v.check(err == nil && strings.TrimSpace(raw) == "udp=none", "UDP/53 to 8.8.8.8 got no reply")
}
