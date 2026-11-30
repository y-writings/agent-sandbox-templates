package pisbx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	assets "github.com/y-writings/agent-sandbox-templates"
)

type route struct{ method, path string }

var (
	modelsRoute = route{"GET,HEAD", "/v1/models"}
	chatRoute   = route{"POST", "/v1/chat/completions"}
)

type policyRule struct {
	decision, host string
	route
}

func readRules(raw, port string) ([]policyRule, error) {
	var rules []policyRule
	var models, chat bool
	for i, line := range strings.Split(raw, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 {
			return nil, fmt.Errorf("bad policy line %d", i+1)
		}
		rule := policyRule{
			fields[0], strings.ReplaceAll(fields[1], "__PORT__", port), route{fields[2], fields[3]},
		}
		if rule.host != "localhost:"+port || !strings.HasPrefix(rule.path, "/") ||
			rule.path == "/" || rule.path == "/**" || !validMethod(rule.method) {
			return nil, fmt.Errorf("policy line %d is not allowed", i+1)
		}
		switch {
		case rule.decision == "deny":
		case rule.decision == "allow" && rule.route == modelsRoute:
			models = true
		case rule.decision == "allow" && rule.route == chatRoute:
			chat = true
		default:
			return nil, fmt.Errorf("policy line %d is not allowed", i+1)
		}
		rules = append(rules, rule)
	}
	if !models || !chat {
		return nil, errors.New("policy must contain both LM Studio allows")
	}
	return rules, nil
}

func validMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "ANY", "GET,HEAD":
		return true
	default:
		return false
	}
}

func (a *app) applyPolicy(name, port string) error {
	raw, err := assets.Pi.ReadFile(policyFile)
	if err != nil {
		return err
	}
	rules, err := readRules(string(raw), port)
	if err != nil {
		return err
	}
	a.say("applying LM Studio policy to sandbox %s", name)
	for _, rule := range rules {
		if err := a.sbx("policy", rule.decision, "network", "--sandbox", name, rule.host, "--method", rule.method, "--path", rule.path); err != nil {
			return fmt.Errorf("could not add policy rule %s %s %s%s: %w", rule.decision, rule.method, rule.host, rule.path, err)
		}
		a.info("%s %s %s%s", rule.decision, rule.method, rule.host, rule.path)
	}
	return nil
}

func treeEmpty(value any) bool {
	switch value := value.(type) {
	case nil:
		return true
	case bool:
		return !value
	case float64:
		return value == 0
	case string:
		return value == ""
	case []any:
		for _, child := range value {
			if !treeEmpty(child) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, child := range value {
			if !treeEmpty(child) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func hasAllow(value any) bool {
	switch value := value.(type) {
	case string:
		return strings.EqualFold(value, "allow")
	case []any:
		return slices.ContainsFunc(value, hasAllow)
	case map[string]any:
		for _, child := range value {
			if hasAllow(child) {
				return true
			}
		}
	}
	return false
}

func (a *app) preset() (string, error) {
	raw, err := a.sbxOutput("policy", "ls", "--json", "--created-via", "default", "--decision", "allow")
	if err != nil {
		if strings.Contains(err.Error(), "global network policy has not been initialized") ||
			strings.Contains(string(raw), "global network policy has not been initialized") {
			return "uninitialized", nil
		}
		return "", fmt.Errorf("cannot prove the global preset is deny-all: %w", err)
	}
	var data any
	if json.Unmarshal(raw, &data) == nil {
		if treeEmpty(data) {
			return "empty", nil
		}
		if hasAllow(data) {
			return "allows", nil
		}
	}
	return "", fmt.Errorf("cannot prove the global preset is deny-all. Output: %s", raw)
}

func (a *app) checkPreset() error {
	state, err := a.preset()
	if err != nil {
		return err
	}
	switch state {
	case "empty":
		return nil
	case "uninitialized":
		return errors.New("global network policy is not initialized. Run: pi-sbx setup")
	default:
		return errors.New("global policy has default allow rules. Run: pi-sbx setup --set-preset deny-all")
	}
}

func (a *app) checkAllowList(name, port string) error {
	args := []string{"policy", "ls"}
	if name != "" {
		args = append(args, name)
	}
	raw, err := a.sbxOutput(append(args, "--json", "--wide", "--decision", "allow")...)
	if err != nil {
		return fmt.Errorf("cannot list network allows: %w", err)
	}
	if matchesAllowList(raw, port, name != "") {
		return nil
	}
	return fmt.Errorf("cannot prove that every allow is one of the two LM Studio rules on port %s. Output: %s", port, raw)
}

func matchesAllowList(raw []byte, port string, requireBoth bool) bool {
	var data any
	if json.Unmarshal(raw, &data) != nil {
		return false
	}
	seen := make(map[route]bool)
	if !collectAllows(data, "localhost:"+port, seen) {
		return false
	}
	return seen[modelsRoute] && seen[chatRoute] || !requireBoth && treeEmpty(data)
}

func collectAllows(value any, host string, seen map[route]bool) bool {
	switch value := value.(type) {
	case []any:
		for _, child := range value {
			if !collectAllows(child, host, seen) {
				return false
			}
		}
		return true
	case map[string]any:
		var hosts, methods, paths []string
		var fields, nested bool
		for key, child := range value {
			var field *[]string
			switch strings.ToLower(key) {
			case "resource", "resources", "host", "hosts", "destination", "destinations", "pattern", "patterns":
				field = &hosts
			case "method", "methods":
				field = &methods
			case "path", "paths":
				field = &paths
			case "decision", "action":
				if decision, ok := child.(string); !ok || !strings.EqualFold(decision, "allow") {
					return false
				}
				fields = true
			default:
				switch child.(type) {
				case map[string]any, []any:
					if !collectAllows(child, host, seen) {
						return false
					}
					nested = true
				}
			}
			if field != nil {
				fields = true
				values, ok := ruleStrings(child)
				if !ok {
					return false
				}
				*field = append(*field, values...)
			}
		}
		if !fields {
			return nested || treeEmpty(value)
		}
		if len(hosts) == 0 || len(methods) == 0 || len(paths) == 0 {
			return false
		}
		for _, candidate := range hosts {
			if !strings.EqualFold(candidate, host) {
				return false
			}
		}
		var parts []string
		for _, method := range methods {
			for _, part := range strings.Split(method, ",") {
				part = strings.ToUpper(strings.TrimSpace(part))
				if part == "" {
					return false
				}
				parts = append(parts, part)
			}
		}
		slices.Sort(parts)
		method := strings.Join(slices.Compact(parts), ",")
		for _, path := range paths {
			r := route{method, path}
			if r != modelsRoute && r != chatRoute {
				return false
			}
			seen[r] = true
		}
		return true
	default:
		return treeEmpty(value)
	}
}

func ruleStrings(value any) ([]string, bool) {
	switch value := value.(type) {
	case string:
		return []string{value}, value != ""
	case []any:
		var result []string
		for _, item := range value {
			values, ok := ruleStrings(item)
			if !ok {
				return nil, false
			}
			result = append(result, values...)
		}
		return result, len(result) > 0
	case map[string]any:
		var result []string
		for _, key := range []string{"resource", "host", "pattern", "value", "name"} {
			if child, ok := value[key]; ok {
				values, ok := ruleStrings(child)
				if !ok {
					return nil, false
				}
				result = append(result, values...)
			}
		}
		return result, len(result) > 0
	default:
		return nil, false
	}
}

func parseDecision(raw []byte) string {
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	decision := ""
	for _, key := range []string{"decision", "action", "allowed"} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		var parsed string
		switch value := value.(type) {
		case string:
			if key != "allowed" {
				switch strings.ToLower(value) {
				case "allow", "allowed", "accept", "accepted":
					parsed = "allow"
				case "deny", "denied", "block", "blocked", "reject", "rejected":
					parsed = "deny"
				}
			}
		case bool:
			if key == "allowed" {
				parsed = "deny"
				if value {
					parsed = "allow"
				}
			}
		}
		if parsed == "" || decision != "" && decision != parsed {
			return ""
		}
		decision = parsed
	}
	return decision
}

func (a *app) expectDecision(want string, args ...string) error {
	raw, err := a.sbxOutput(append(append([]string{"policy", "check"}, args...), "--json")...)
	if err != nil {
		// Some sbx versions use exit status 1 for a denied request.
		var exitErr *exec.ExitError
		if want != "deny" || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return err
		}
	}
	if got := parseDecision(raw); got != want {
		return fmt.Errorf("policy check for %s wanted %s, got %q. Output: %s", args[len(args)-1], want, got, raw)
	}
	return nil
}

func otherPort(port string) string {
	n, _ := strconv.Atoi(port)
	if n == 65535 {
		return "65534"
	}
	return strconv.Itoa(n + 1)
}

func (a *app) checkSandboxPolicy(name, port string) error {
	for _, check := range []struct{ want, method, path string }{
		{"allow", "GET", "/v1/models"},
		{"allow", "POST", "/v1/chat/completions"},
		{"deny", "POST", "/api/v1/models/download"},
		{"deny", "GET", "/api/v1/models"},
		{"deny", "POST", "/v1/completions"},
	} {
		if err := a.expectDecision(check.want, "http", "--sandbox", name, "--method", check.method, "http://localhost:"+port+check.path); err != nil {
			return err
		}
	}
	for _, host := range []string{
		"github.com:443", "api.openai.com:443", "api.anthropic.com:443",
		"example.com:443", "1.1.1.1:443", "localhost:22", "localhost:" + otherPort(port),
	} {
		if err := a.expectDecision("deny", "network", "--sandbox", name, host); err != nil {
			return err
		}
	}
	if err := a.expectDecision("deny", "network", "--protocol", "udp", "--sandbox", name, "8.8.8.8:53"); err != nil {
		return err
	}
	for _, filter := range [][]string{{"--created-via", "approval"}, {"--source", "kit"}} {
		raw, err := a.sbxOutput(append([]string{"policy", "ls", name, "--json", "--decision", "allow"}, filter...)...)
		if err != nil {
			return err
		}
		var data any
		if json.Unmarshal(raw, &data) != nil || !treeEmpty(data) {
			return fmt.Errorf("cannot rule out a network allow from %s for sandbox %s. Output: %s", filter[1], name, raw)
		}
	}
	return a.checkAllowList(name, port)
}
