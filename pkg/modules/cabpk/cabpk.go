// Package cabpk validates and applies CABPK cloud-config from a local file.
// It supports write_files with plain content and runcmd with shell strings or
// argument arrays. The users directive may select the default user.
// Each phase reads cloud_config_path. Apply can skip an already completed run
// when creates names a regular file that runcmd writes after its work succeeds.
package cabpk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kubesphere/kubekey/v4/pkg/modules/internal"
)

// CloudConfigFormat identifies the CABPK cloud-config payload format.
const CloudConfigFormat = "cloud-config"

type args struct {
	Phase           string `json:"phase"`
	CloudConfigPath string `json:"cloud_config_path"`
	// Creates is an optional target file that runcmd creates on completion.
	Creates string `json:"creates"`
	// BindingID and OperationID identify the CAPKK host binding and operation
	// that produced the bootstrap input. They are accepted for playbook
	// compatibility and are not used by the module itself.
	BindingID   string `json:"binding_id"`
	OperationID string `json:"operation_id"`
}

// ModuleCABPK validates the entire payload before connecting to the host.
// Only the apply phase opens a connector.
func ModuleCABPK(ctx context.Context, opts internal.ExecOptions) (string, string, error) {
	out, err := run(ctx, opts)
	if err != nil {
		return internal.StdoutFailed, "", err
	}
	return out, "", nil
}

func run(ctx context.Context, opts internal.ExecOptions) (string, error) {
	var a args
	dec := json.NewDecoder(bytes.NewReader(opts.Args.Raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || !json.Valid(opts.Args.Raw) {
		return "", invalid("cabpk", "invalid module arguments")
	}
	if a.Phase != "precheck" && a.Phase != "apply" {
		return "", invalid("cabpk.phase", "expected precheck or apply")
	}
	vars, err := opts.GetAllVariables()
	if err != nil {
		return "", invalid("cabpk", "could not get target variables")
	}
	configPath, err := render(a.CloudConfigPath, "cabpk.cloud_config_path", vars)
	if err != nil {
		return "", err
	}
	if !validFilePath(configPath) {
		return "", invalid("cabpk.cloud_config_path", "expected a clean absolute file path")
	}
	creates, err := render(a.Creates, "cabpk.creates", vars)
	if err != nil {
		return "", err
	}
	if a.Creates != "" && !validFilePath(creates) {
		return "", invalid("cabpk.creates", "expected a clean absolute file path")
	}

	payload, err := os.ReadFile(configPath)
	if err != nil {
		return "", invalid("cabpk.cloud_config_path", "could not read cloud-config")
	}
	cfg, err := parseBootstrap(payload, vars)
	if err != nil {
		return "", err
	}
	for _, file := range cfg.files {
		if file.path == creates {
			return "", invalid("cabpk.creates", "the completion file must be created by runcmd")
		}
	}
	if a.Phase == "precheck" {
		return fmt.Sprintf("CABPK input validated (%d files, %d commands)", len(cfg.files), len(cfg.commands)), nil
	}
	return apply(ctx, opts, cfg, creates)
}

func apply(ctx context.Context, opts internal.ExecOptions, cfg bootstrap, creates string) (string, error) {
	conn, err := opts.GetConnector(ctx)
	if err != nil {
		return "", invalid("cabpk.apply", "could not connect to the target")
	}
	defer conn.Close(ctx)

	if creates != "" {
		cmd := "if test -f " + shellQuote(creates) + "; then printf present; else printf absent; fi"
		out, _, err := conn.ExecuteCommand(ctx, cmd)
		state := strings.TrimSpace(string(out))
		if err != nil || (state != "present" && state != "absent") {
			return "", invalid("cabpk.creates", "could not check the completion file")
		}
		if state == "present" {
			return internal.StdoutSkip, nil
		}
	}

	for i, file := range cfg.files {
		if err := conn.PutFile(ctx, file.content, file.path, file.mode); err != nil {
			return "", fmt.Errorf("cabpk.write_files[%d] delivery failed", i)
		}
		if file.owner != "" {
			cmd := "chown " + shellQuote(file.owner) + " " + shellQuote(file.path)
			if _, _, err := conn.ExecuteCommand(ctx, cmd); err != nil {
				return "", fmt.Errorf("cabpk.write_files[%d].owner could not be set", i)
			}
		}
	}
	for i, cmd := range cfg.commands {
		if _, _, err := conn.ExecuteCommand(ctx, cmd); err != nil {
			return "", fmt.Errorf("cabpk.runcmd[%d] failed", i)
		}
	}
	return fmt.Sprintf("CABPK applied (%d files, %d commands)", len(cfg.files), len(cfg.commands)), nil
}
