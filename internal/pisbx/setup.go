package pisbx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	assets "github.com/y-writings/agent-sandbox-templates"
)

var hostSettings = []struct {
	key, value, effect string
}{
	{"ssh.agentForwardingEnabled", "false", "sandboxes cannot use the host SSH agent, including 1Password"},
	{"browser.enabled", "false", "sandboxes cannot open the host browser, including localhost OAuth"},
	{"skills.defaultMode", "off", "new sandboxes do not mount the shared skills store"},
	{"model.server.enabled", "false", "the bundled model server does not start or download a runtime"},
	{"telemetry.disabled", "true", "CLI and daemon telemetry are disabled"},
	{"diagnostics.autoUpload", "no", "automatic diagnostic uploads are disabled"},
	{"clipboard.imagePaste", "false", "sandboxes cannot read host clipboard images"},
	{"clipboard.textCopy", "false", "sandboxes cannot write host clipboard text"},
	{"clone.legacyTcpRemote", "false", "clone-mode fetch stays on the user-only daemon socket"},
	{"feature.udp-egress", "false", "outbound UDP is blocked"},
}

func setupOptions(args []string) (check, reset bool, err error) {
	for len(args) > 0 {
		switch args[0] {
		case "--check":
			check = true
		case "--set-preset":
			if len(args) < 2 || args[1] != "deny-all" {
				return false, false, errors.New("only --set-preset deny-all is accepted")
			}
			reset = true
			args = args[1:]
		default:
			return false, false, fmt.Errorf("unknown setup argument: %s", args[0])
		}
		args = args[1:]
	}
	return check, reset, nil
}

func (a *app) setting(key string) (string, error) {
	raw, err := a.sbxOutput("settings", "get", key, "--json")
	if err != nil {
		return "", err
	}
	var result struct{ Value any }
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	if feature, ok := result.Value.(map[string]any); ok {
		result.Value = feature["enabled"]
	}
	switch value := result.Value.(type) {
	case bool:
		return strconv.FormatBool(value), nil
	case string:
		return value, nil
	default:
		return "", fmt.Errorf("unexpected value for sbx setting %s", key)
	}
}

func (a *app) checkHostSettings() error {
	for _, setting := range hostSettings {
		value, err := a.setting(setting.key)
		if err != nil {
			return fmt.Errorf("cannot read sbx setting %s. If signed out, run sbx login: %w", setting.key, err)
		}
		if value != setting.value {
			return fmt.Errorf("sbx setting %s is %s, want %s. These settings affect every local sandbox. Run: %s setup", setting.key, value, setting.value, a.template.cli())
		}
	}
	return nil
}

func (a *app) applyHostSettings() error {
	a.say("host settings (each one applies to every local sandbox)")
	for _, setting := range hostSettings {
		a.info("%s=%s (%s)", setting.key, setting.value, setting.effect)
	}
	for _, setting := range hostSettings {
		value := setting.value
		if setting.key == "feature.udp-egress" {
			got, err := a.setting(setting.key)
			if err != nil {
				return err
			}
			if got == value {
				continue
			}
			value = `{"enabled":false,"variant":"","variantPayload":""}`
		}
		if err := a.sbx("settings", "set", setting.key, value); err != nil {
			return err
		}
	}
	a.say("restarting the sbx daemon to apply these settings")
	a.info("A daemon restart drops existing sandbox proxy connections.")
	if err := a.sbx("daemon", "restart"); err != nil {
		return err
	}
	return a.checkHostSettings()
}

func (a *app) setup(check, reset bool) error {
	if check {
		if err := a.checkHostSettings(); err != nil {
			return err
		}
		if err := a.checkPreset(); err != nil {
			return err
		}
		a.info("setup check passed")
		return nil
	}

	configPath := filepath.Join(a.home, "config.env")
	if _, err := os.Stat(configPath); errors.Is(err, fs.ErrNotExist) {
		example, err := assets.Files.ReadFile(configExample)
		if err != nil {
			return err
		}
		if err := writeFile(configPath, example); err != nil {
			return err
		}
		a.info("wrote %s from the example. Edit context_window and max_tokens.", configPath)
	} else if err != nil {
		return err
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	version, err := a.version()
	if err != nil {
		return err
	}
	a.say("%s", version)
	if _, err := a.setting("clipboard.imagePaste"); err != nil {
		return fmt.Errorf("sbx is not ready to read settings. If signed out, run sbx login: %w", err)
	}
	if err := a.applyHostSettings(); err != nil {
		return err
	}
	if err := a.setupPreset(reset); err != nil {
		return err
	}
	if err := a.setupModel(configPath, cfg); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(a.home, "setup.stamp"), []byte(time.Now().UTC().Format(time.RFC3339)+"\n")); err != nil {
		return err
	}
	a.say("setup finished")
	a.info("Next: edit %s, then run: %s build && %s verify", configPath, a.template.cli(), a.template.cli())
	return nil
}

func (a *app) setupPreset(reset bool) error {
	state, err := a.preset()
	if err != nil {
		return err
	}
	switch state {
	case "empty":
		a.info("global preset has no default allow rules")
		return nil
	case "uninitialized":
		a.say("initializing global network policy to deny-all")
		a.info("deny-all removes the balanced baseline for every sandbox on this machine.")
	case "allows":
		if !reset {
			return fmt.Errorf("global policy is not deny-all. Switching deletes every local rule and stops every sandbox. Re-run: %s setup --set-preset deny-all", a.template.cli())
		}
		a.warn("resetting local policy. This deletes every local rule, stops running sandboxes, and then sets deny-all.")
		if err := a.sbx("policy", "reset", "--force"); err != nil {
			return err
		}
	}
	return a.sbx("policy", "init", "deny-all")
}

func (a *app) setupModel(path string, cfg config) error {
	if cfg.model != "" {
		a.info("model_id is already set")
		return nil
	}
	ids, err := a.hostModelIDs(cfg.port)
	if err != nil {
		a.warn("LM Studio is not answering on 127.0.0.1:%s. Start it, then re-run setup or set model_id in config.env.", cfg.port)
		return nil
	}
	if len(ids) != 1 {
		a.warn("LM Studio lists %d models. Set model_id in config.env to one of:", len(ids))
		for _, id := range ids {
			a.info("%s", id)
		}
		return nil
	}
	if !modelID.MatchString(ids[0]) {
		return errors.New("LM Studio returned a model_id this template will not write")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	current, err := parseConfig(string(raw))
	if err != nil {
		return err
	}
	if current.model != "" || current.port != cfg.port {
		return nil // An edit while setup was running takes precedence.
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, "model_id=") {
			lines[i], found = "model_id="+ids[0], true
		}
	}
	if !found {
		lines = append(lines, "model_id="+ids[0])
	}
	if err := writeFile(path, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return err
	}
	a.info("model_id=%s", ids[0])
	return nil
}
