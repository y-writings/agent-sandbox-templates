package pisbx

import "strings"

type agentTemplate struct {
	name, displayName string
	configDir         string
	configFiles       []string
}

var piTemplate = agentTemplate{
	name: "pi", displayName: "pi",
	configDir: agentDir, configFiles: []string{"models.json", "settings.json"},
}

var openCodeTemplate = agentTemplate{
	name: "opencode", displayName: "OpenCode",
	configDir: "files/home", configFiles: []string{"opencode.json"},
}

const openCodeInGuest = "/usr/local/bin/opencode-sbx-agent"

func (t agentTemplate) cli() string       { return t.name + "-sbx" }
func (t agentTemplate) homeEnv() string   { return strings.ToUpper(t.name) + "_SBX_HOME" }
func (t agentTemplate) source() string    { return "templates/" + t.name }
func (t agentTemplate) imageRepo() string { return "sbx/" + t.name + "-image" }

func (t agentTemplate) launchArgs() []string {
	if t.name == openCodeTemplate.name {
		return []string{openCodeInGuest, "--standalone"}
	}
	return []string{"pi"}
}
