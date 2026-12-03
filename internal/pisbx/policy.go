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

func (a *app) preset() (string, error) {
	for _, kind := range []string{"network", "http"} {
		raw, err := a.sbxOutput("policy", "ls", "--json", "--type", kind, "--created-via", "default", "--decision", "allow")
		if err != nil {
			if strings.Contains(err.Error(), "global network policy has not been initialized") ||
				strings.Contains(string(raw), "global network policy has not been initialized") {
				return "uninitialized", nil
			}
			return "", fmt.Errorf("cannot prove the global preset is deny-all: %w", err)
		}
		rows, ok := policyRows(raw)
		if !ok {
			return "", fmt.Errorf("cannot prove the global preset is deny-all. Output: %s", raw)
		}
		if len(rows) != 0 {
			return "allows", nil
		}
	}
	return "empty", nil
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
	for _, kind := range []string{"network", "http"} {
		args := []string{"policy", "ls"}
		if name != "" {
			args = append(args, name)
		}
		raw, err := a.sbxOutput(append(args, "--json", "--wide", "--type", kind, "--decision", "allow")...)
		if err != nil {
			return fmt.Errorf("cannot list %s allows: %w", kind, err)
		}
		if kind == "network" {
			rows, ok := policyRows(raw)
			if !ok || len(rows) != 0 {
				return fmt.Errorf("cannot prove there are no whole-destination network allows. Output: %s", raw)
			}
		} else if !matchesAllowList(raw, port, name != "") {
			return fmt.Errorf("cannot prove that every HTTP allow is one of the two LM Studio rules on port %s. Output: %s", port, raw)
		}
	}
	return nil
}

func matchesAllowList(raw []byte, port string, requireBoth bool) bool {
	rows, ok := policyRows(raw)
	if !ok {
		return false
	}
	seen := make(map[route]bool)
	for _, row := range rows {
		if !collectAllows(row, "localhost:"+port, seen) {
			return false
		}
	}
	return seen[modelsRoute] && seen[chatRoute] || !requireBoth && len(rows) == 0
}

// policyRows accepts only the JSON shapes covered by fixtures. An unfamiliar
// shape must block startup until it has been checked against sbx output.
func policyRows(raw []byte) ([]any, bool) {
	var data any
	if json.Unmarshal(raw, &data) != nil {
		return nil, false
	}
	switch value := data.(type) {
	case []any:
		return value, true
	case map[string]any:
		if len(value) < 1 || len(value) > 2 {
			return nil, false
		}
		for key := range value {
			if key != "rules" && key != "count" {
				return nil, false
			}
		}
		rows, ok := value["rules"].([]any)
		if !ok {
			return nil, false
		}
		if count, exists := value["count"]; exists {
			n, ok := count.(float64)
			if !ok || n != float64(len(rows)) {
				return nil, false
			}
		}
		return rows, true
	default:
		return nil, false
	}
}

func collectAllows(value any, host string, seen map[route]bool) bool {
	switch value := value.(type) {
	case map[string]any:
		if _, ok := value["http_targets"]; ok {
			return collectSBXHTTPAllow(value, host, seen)
		}
		var hosts, methods, paths []string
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
			default:
				return false
			}
			if field != nil {
				values, ok := ruleStrings(child)
				if !ok {
					return false
				}
				*field = append(*field, values...)
			}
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
		return false
	}
}

func collectSBXHTTPAllow(row map[string]any, host string, seen map[route]bool) bool {
	// Accept only known rule fields and metadata. Unknown fields could change
	// what the rule matches.
	for key, value := range row {
		switch key {
		case "resource_type", "decision", "resources", "actions", "methods", "http_targets",
			"id", "name", "policy_id", "policy_name", "scope", "applies_to", "profiles",
			"origin", "layer", "reason", "editable", "sandbox_id", "provenance":
		case "status":
			if value != "active" {
				return false
			}
		default:
			return false
		}
	}
	if row["resource_type"] != "http" || row["decision"] != "allow" {
		return false
	}
	resources, ok := row["resources"].([]any)
	if !ok || len(resources) != 1 || resources[0] != host {
		return false
	}
	targets, ok := row["http_targets"].([]any)
	if !ok || len(targets) != 1 {
		return false
	}
	target, ok := targets[0].(map[string]any)
	if !ok || len(target) != 2 || target["host"] != host {
		return false
	}

	var allowed route
	switch target["path"] {
	case modelsRoute.path:
		allowed = modelsRoute
	case chatRoute.path:
		allowed = chatRoute
	default:
		return false
	}
	wantMethods := strings.Split(allowed.method, ",")
	methods, _ := row["methods"].([]any)
	actions, _ := row["actions"].([]any)
	if len(methods) != len(wantMethods) || len(actions) != len(wantMethods) {
		return false
	}
	for _, method := range wantMethods {
		if !slices.Contains(methods, any(method)) ||
			!slices.Contains(actions, any("http:request:"+strings.ToLower(method))) {
			return false
		}
	}
	seen[allowed] = true
	return true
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
		for key, child := range value {
			switch key {
			case "resource", "host", "pattern", "value", "name":
			default:
				return nil, false
			}
			values, ok := ruleStrings(child)
			if !ok {
				return nil, false
			}
			result = append(result, values...)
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
		if key == "action" && parsed == "" {
			if _, ok := value.(string); ok {
				// sbx also uses action for request types such as http:request:get.
				continue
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
		{"deny", "GET", "/mcp"},
		{"deny", "POST", "/v1/completions"},
	} {
		if err := a.expectDecision(check.want, "http", "--sandbox", name, "--method", check.method, "http://localhost:"+port+check.path); err != nil {
			return err
		}
	}
	for _, host := range []string{
		"github.com:443", "api.github.com:443", "api.openai.com:443", "api.anthropic.com:443",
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
		for _, kind := range []string{"network", "http"} {
			raw, err := a.sbxOutput(append([]string{"policy", "ls", name, "--json", "--type", kind, "--decision", "allow"}, filter...)...)
			if err != nil {
				return err
			}
			rows, ok := policyRows(raw)
			if !ok || len(rows) != 0 {
				return fmt.Errorf("cannot rule out a %s allow from %s for sandbox %s. Output: %s", kind, filter[1], name, raw)
			}
		}
	}
	return a.checkAllowList(name, port)
}
