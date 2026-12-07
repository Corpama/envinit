package configure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

func (t *Template) Report() string {
	var out strings.Builder
	fmt.Fprintf(&out, "目标平台（只读）: %s / %s / %s\n机器行: %d\n", t.Bundle.Platform.OSFamily, t.Bundle.Platform.PackageManager, t.Bundle.Platform.NetworkBackend, len(t.Table.Rows))
	for _, group := range []struct {
		label string
		items []string
	}{{"提示", t.Info}, {"需 review", t.Review}, {"待填写/确认", t.Pending}} {
		fmt.Fprintf(&out, "\n%s (%d):\n", group.label, len(group.items))
		for _, item := range group.items {
			fmt.Fprintf(&out, "  - %s\n", item)
		}
	}
	fmt.Fprintln(&out, "\n可通过 config 参数表或外部编辑器补齐 inventory；这是配置模板，补齐规划后再用于部署。")
	return out.String()
}

// Diff renders complete before/after lines; JSON secret-bearing fields are
// redacted in both sides. Data written to disk is never redacted.
func Diff(name string, before, after []byte, isJSON bool) string {
	if bytes.Equal(before, after) {
		return name + ": 无变化\n"
	}
	if isJSON {
		before = redactJSON(before)
		after = redactJSON(after)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s (原内容)\n+++ %s (拟保存)\n", name, name)
	for _, side := range []struct {
		prefix string
		data   []byte
	}{{"-", before}, {"+", after}} {
		// Blank lines are part of the content: an empty inventory row or a blank
		// separator in a template must stay visible in the preview.
		for _, line := range strings.Split(strings.TrimSuffix(string(side.data), "\n"), "\n") {
			fmt.Fprintln(&out, side.prefix+line)
		}
	}
	return out.String()
}

// secretFieldNames lists the field names whose whole value is hidden in a
// preview. Name matching alone is not enough, so string values are also scanned
// for credential shapes.
var secretFieldNames = []string{
	"password", "passwd", "secret", "token", "api_key", "apikey",
	"private_key", "privatekey", "credential", "passphrase",
	"environment", "options", "command",
}

var (
	privateKeyValue = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	publicKeyValue  = regexp.MustCompile(`(?m)^\s*(?:ssh-rsa|ssh-dss|ssh-ed25519|ecdsa-sha2-nistp[0-9]+)\s+[A-Za-z0-9+/=]+.*$`)
	secretAssign    = regexp.MustCompile(`(?i)(\b[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|private[_-]?key|passphrase)[a-z0-9_.-]*\s*[:=]\s*)("[^"]*"|'[^']*'|\S+)`)
)

// redactSecretText hides credential shapes inside a free-form string value.
func redactSecretText(text string) string {
	if text == "" {
		return text
	}
	text = privateKeyValue.ReplaceAllString(text, "[redacted private key]")
	text = publicKeyValue.ReplaceAllString(text, "[redacted public key]")
	return secretAssign.ReplaceAllString(text, "${1}[redacted]")
}

func isSecretFieldName(key string) bool {
	lower := strings.ToLower(key)
	for _, name := range secretFieldNames {
		if strings.Contains(lower, name) {
			return true
		}
	}
	return false
}

func redactJSON(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	var value any
	if json.Unmarshal(data, &value) != nil {
		return []byte("[unparseable original JSON; content hidden]")
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, item := range v {
				if isSecretFieldName(key) {
					v[key] = "[redacted]"
					continue
				}
				if text, ok := item.(string); ok {
					v[key] = redactSecretText(text)
					continue
				}
				walk(item)
			}
		case []any:
			for index, item := range v {
				if text, ok := item.(string); ok {
					v[index] = redactSecretText(text)
					continue
				}
				walk(item)
			}
		}
	}
	walk(value)
	result, _ := json.MarshalIndent(value, "", "  ")
	return result
}
