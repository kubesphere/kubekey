package cabpk

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"unicode"

	"github.com/cockroachdb/errors"
	"gopkg.in/yaml.v3"
)

type bootstrap struct {
	files    []file
	commands []string
}

type file struct {
	path    string
	content []byte
	mode    fs.FileMode
	owner   string
}

func invalid(field, reason string) error {
	return errors.Errorf("InvalidBootstrapData: %s: %s", field, reason)
}

var yamlLine = regexp.MustCompile(`^yaml: line ([0-9]+):`)

func parseBootstrap(data []byte, vars map[string]any) (bootstrap, error) {
	var cfg bootstrap
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		field := "cloud-config"
		if match := yamlLine.FindStringSubmatch(err.Error()); match != nil {
			field += " line " + match[1]
		}
		return cfg, invalid(field, "malformed YAML")
	}
	if err := dec.Decode(&extra); err != io.EOF {
		return cfg, invalid("cloud-config", "expected exactly one YAML document")
	}
	err := fields(doc.Content[0], "", func(name, field string, node *yaml.Node) error {
		switch name {
		case "write_files":
			if node.Kind != yaml.SequenceNode {
				return invalid(field, "expected a list")
			}
			for i, node := range node.Content {
				file, err := parseFile(node, fmt.Sprintf("%s[%d]", field, i), vars)
				if err != nil {
					return err
				}
				cfg.files = append(cfg.files, file)
			}
		case "runcmd":
			if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
				return invalid(field, "expected a non-empty list")
			}
			for i, node := range node.Content {
				cmd, err := parseCommand(node, fmt.Sprintf("%s[%d]", field, i), vars)
				if err != nil {
					return err
				}
				cfg.commands = append(cfg.commands, cmd)
			}
		case "users":
			return validateUsers(node, field)
		default:
			return invalid(field, "directive is unsupported")
		}
		return nil
	})
	if err == nil && len(cfg.commands) == 0 {
		err = invalid("runcmd", "expected a non-empty list")
	}
	return cfg, err
}

// Only known field names appear verbatim in diagnostics. The position of an
// unknown key identifies it without copying arbitrary payload into an error.
func fields(node *yaml.Node, base string, parse func(name, field string, value *yaml.Node) error) error {
	if node.Kind != yaml.MappingNode || node.ShortTag() != "!!map" {
		if base == "" {
			base = "cloud-config"
		}
		return invalid(base, "expected a mapping")
	}
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		var field string
		switch key.Value {
		case "write_files", "runcmd", "users", "disk_setup", "fs_setup", "mounts", "ntp",
			"path", "content", "permissions", "owner", "encoding", "append", "defer", "source",
			"name", "passwd", "primary_group", "groups", "gecos", "inactive", "shell", "lock_passwd",
			"sudo", "ssh_authorized_keys", "homedir":
			field = key.Value
			if base != "" {
				field = base + "." + field
			}
		default:
			field = fmt.Sprintf("%s[unknown key %d]", base, i/2)
		}
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || seen[key.Value] {
			return invalid(field, "invalid or duplicate field")
		}
		seen[key.Value] = true
		if err := parse(key.Value, field, node.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

var accountName = regexp.MustCompile(`^(?:[a-zA-Z_][a-zA-Z0-9_.-]*|[0-9]+)$`)

func validAccount(name string) bool {
	if !accountName.MatchString(name) {
		return false
	}
	if name[0] >= '0' && name[0] <= '9' {
		id, err := strconv.ParseUint(name, 10, 32)
		return err == nil && id != 1<<32-1
	}
	return true
}

func validFilePath(value string) bool {
	return path.IsAbs(value) && value != "/" && path.Clean(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func parseFile(node *yaml.Node, base string, vars map[string]any) (file, error) {
	f := file{mode: 0o644}
	err := fields(node, base, func(name, field string, node *yaml.Node) error {
		switch name {
		case "append", "defer":
			if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!bool" || !strings.EqualFold(node.Value, "false") {
				return invalid(field, "only false is supported")
			}
			return nil
		case "path", "content", "permissions", "owner", "encoding":
		default:
			return invalid(field, "file attribute is unsupported")
		}

		var value string
		var err error
		if name == "permissions" && node.Kind == yaml.ScalarNode && node.ShortTag() == "!!int" {
			value = node.Value
		} else {
			value, err = scalar(node, field, vars)
			if err != nil {
				return err
			}
		}
		switch name {
		case "path":
			if !validFilePath(value) {
				return invalid(field, "expected a clean absolute file path")
			}
			f.path = value
		case "content":
			f.content = []byte(value)
		case "permissions":
			mode, err := strconv.ParseUint(value, 8, 9)
			if err != nil {
				return invalid(field, "expected an octal mode from 0000 to 0777")
			}
			f.mode = fs.FileMode(mode)
		case "owner":
			owner, group, hasGroup := strings.Cut(value, ":")
			if !validAccount(owner) || (hasGroup && !validAccount(group)) {
				return invalid(field, "expected an owner or owner:group")
			}
			f.owner = value
		case "encoding":
			if value != "" && value != "plain" {
				return invalid(field, "only plain content is supported")
			}
		}
		return nil
	})
	if err == nil && f.path == "" {
		err = invalid(base+".path", "field is required")
	}
	return f, err
}

func parseCommand(node *yaml.Node, field string, vars map[string]any) (string, error) {
	if node.Kind != yaml.SequenceNode {
		cmd, err := scalar(node, field, vars)
		if err == nil && (strings.TrimSpace(cmd) == "" || strings.ContainsRune(cmd, 0)) {
			err = invalid(field, "expected a non-empty command without NUL bytes")
		}
		return cmd, err
	}
	if len(node.Content) == 0 {
		return "", invalid(field, "expected a non-empty command array")
	}
	argv := make([]string, len(node.Content))
	for i, node := range node.Content {
		argField := fmt.Sprintf("%s[%d]", field, i)
		arg, err := scalar(node, argField, vars)
		if err != nil {
			return "", err
		}
		if strings.ContainsRune(arg, 0) || (i == 0 && strings.TrimSpace(arg) == "") {
			return "", invalid(argField, "invalid command argument")
		}
		argv[i] = shellQuote(arg)
	}
	return strings.Join(argv, " "), nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// Only the default account selection is supported, with no account changes.
func validateUsers(node *yaml.Node, field string) error {
	if node.Kind != yaml.SequenceNode {
		return invalid(field, "expected a list")
	}
	for i, node := range node.Content {
		item := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" && node.Value == "default":
			continue
		case node.Kind == yaml.MappingNode:
			if err := fields(node, item, func(_, field string, _ *yaml.Node) error {
				return invalid(field, "user configuration is unsupported")
			}); err != nil {
				return err
			}
		}
		return invalid(item, "only the default user is supported")
	}
	return nil
}

func scalar(node *yaml.Node, field string, vars map[string]any) (string, error) {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
		return "", invalid(field, "expected a string")
	}
	return render(node.Value, field, vars)
}

// Render in memory without logging template input, values, or parser errors.
func render(value, field string, vars map[string]any) (string, error) {
	if strings.Contains(value, "{%") || strings.Contains(value, "{#") {
		return "", invalid(field, "unsupported template syntax")
	}
	if !strings.Contains(value, "{{") {
		return value, nil
	}
	tpl, err := template.New("cabpk").Option("missingkey=error").Parse(value)
	if err != nil {
		return "", invalid(field, "malformed template")
	}
	var buf strings.Builder
	if err := tpl.Execute(&buf, vars); err != nil {
		return "", invalid(field, "template could not be rendered")
	}
	return buf.String(), nil
}
