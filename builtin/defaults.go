/*
Copyright 2026 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package builtin

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"strings"
	"text/template"

	"github.com/Masterminds/semver/v3"
	"github.com/cockroachdb/errors"
)

// Defaults contains the initial config templates and localhost inventory.
//
//go:embed defaults
var Defaults embed.FS

// MinorVersionKey returns the v<major>.<minor> key for a Kubernetes version.
func MinorVersionKey(kubeVersion string) (string, error) {
	v, err := semver.StrictNewVersion(strings.TrimPrefix(kubeVersion, "v"))
	if err != nil {
		return "", errors.Wrapf(err, "invalid Kubernetes version %q", kubeVersion)
	}
	return fmt.Sprintf("v%d.%d", v.Major(), v.Minor()), nil
}

// RenderDefaultConfig renders the config template for the given Kubernetes version.
func RenderDefaultConfig(kubeVersion string) ([]byte, error) {
	minor, err := MinorVersionKey(kubeVersion)
	if err != nil {
		return nil, err
	}
	path := "defaults/config/" + minor + ".yaml"
	content, err := Defaults.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Wrapf(err, "unsupported Kubernetes version %q: no default config for %s", kubeVersion, minor)
	}
	if err != nil {
		return nil, errors.Wrapf(err, "read default config for Kubernetes %q", kubeVersion)
	}
	tmpl, err := template.New(path).Parse(string(content))
	if err != nil {
		return nil, errors.Wrapf(err, "parse default config for Kubernetes %q", kubeVersion)
	}
	var data bytes.Buffer
	if err := tmpl.Execute(&data, map[string]any{"kubernetes": map[string]any{"kube_version": kubeVersion}}); err != nil {
		return nil, errors.Wrapf(err, "render default config for Kubernetes %q", kubeVersion)
	}
	return data.Bytes(), nil
}
