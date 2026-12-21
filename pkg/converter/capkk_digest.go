/*
Copyright 2023 The KubeSphere Authors.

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
package converter

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/netip"
	"path"
	"strings"

	"github.com/cockroachdb/errors"
	capkkinfrav1beta1 "github.com/kubesphere/kubekey/api/capkk/infrastructure/v1beta1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

// CAPKKHostSecretMountDir is the directory for a read-only Secret volume that
// projects the selected keys under their original names.
func CAPKKHostSecretMountDir(secretName string) string {
	return path.Join(_const.CAPKKSSHSecretMountDir, secretName)
}

// NormalizeHostTarget returns the address and port that identify an exclusive
// SSH target. Login identity and credentials are independent of this pair.
func NormalizeHostTarget(hostName, addr string, port int32) (string, int32, error) {
	if port < 0 || port > 65535 {
		return "", 0, errors.Errorf("invalid SSH port %d", port)
	}
	if port == 0 {
		port = _const.DefaultSSHPort
	}
	if addr == "" {
		addr = hostName
	}
	if ip, err := netip.ParseAddr(addr); err == nil {
		return ip.Unmap().String(), port, nil
	}
	addr = strings.ToLower(strings.TrimSuffix(addr, "."))
	if len(validation.IsDNS1123Subdomain(addr)) != 0 {
		return "", 0, errors.New("SSH target must be an IP address or DNS name")
	}

	return addr, port, nil
}

// HostCheckDigestInput contains the effective connector settings and the
// identity of the referenced Secret. Options can be supplied as decoded JSON.
type HostCheckDigestInput struct {
	HostName         string
	Addr             string
	Port             int32
	User             string
	ConnectorType    string
	ConnectorOptions map[string]any
	// PrivateKeyPath is the filesystem path for legacy file-based SSH auth.
	PrivateKeyPath        string
	SecretRef             *capkkinfrav1beta1.InventoryHostSecretRef
	SecretUID             types.UID
	SecretResourceVersion string
}

// ComputeHostCheckDigest identifies the connection configuration a host check
// validated. A Secret rotation changes the digest through its metadata.
func ComputeHostCheckDigest(in HostCheckDigestInput) (string, error) {
	addr, port, err := NormalizeHostTarget(in.HostName, in.Addr, in.Port)
	if err != nil {
		return "", err
	}
	if in.User == "" {
		in.User = _const.DefaultSSHUser
	}
	if in.ConnectorType == "" {
		in.ConnectorType = _const.DefaultSSHConnectorType
	}
	// The typed fields above are authoritative for these connector settings.
	opts := make(map[string]any, len(in.ConnectorOptions))
	for key, value := range in.ConnectorOptions {
		switch key {
		case "host", "port", "user", "type", "secretRef", "secret_ref":
			continue
		}
		opts[key] = value
	}
	options, err := digestConfig(opts, false)
	if err != nil {
		return "", err
	}

	return hashJSON(map[string]any{
		"targetAddr": addr, "effectivePort": port, "user": in.User,
		"connectorType": in.ConnectorType, "connectorOptions": options,
		"privateKeyPath": in.PrivateKeyPath,
		"secretRef":      in.SecretRef, "secretUID": in.SecretUID,
		"secretResourceVersion": in.SecretResourceVersion,
	})
}

// ComputeComponentConfigDigest identifies an effective component configuration,
// including its version, Helm values, manifests, and artifact or image selection.
func ComputeComponentConfigDigest(componentName, version string, effectiveConfig map[string]any) (string, error) {
	if effectiveConfig == nil {
		effectiveConfig = map[string]any{}
	}
	config, err := digestConfig(effectiveConfig, true)
	if err != nil {
		return "", err
	}

	return hashJSON(map[string]any{"component": componentName, "version": version, "config": config})
}

func hashJSON(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", errors.Wrap(err, "encode digest input")
	}
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:]), nil
}

func digestConfig(config map[string]any, component bool) (any, error) {
	// Round-trip typed collections and raw JSON into a common representation
	// before filtering and hashing. Keep integer precision.
	data, err := json.Marshal(config)
	if err != nil {
		return nil, errors.Wrap(err, "encode digest configuration")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, errors.Wrap(err, "decode digest configuration")
	}

	return digestValue(value, component), nil
}

func digestValue(value any, component bool) any {
	switch value := value.(type) {
	case map[string]any:
		isSecret := value["kind"] == "Secret"
		for key, child := range value {
			field := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(key), "_", ""), "-", "")
			switch field {
			case "password", "privatekey", "privatekeycontent", "passphrase", "token",
				"accesstoken", "bearertoken", "authorization", "clientkeydata":
				delete(value, key)
				continue
			}
			if component {
				switch field {
				case "taskid", "operationid", "attempt", "credentials", "temporarycredentials", "kubeconfig",
					"kubeconfigpath", "workclusterkubeconfig", "capkkworkclusterkubeconfig",
					"bootstrapsecretname", "bootstrapsecretuid", "bootstrapsecretresourceversion", "hmacsecretname":
					delete(value, key)
					continue
				case "data", "stringdata":
					if isSecret {
						delete(value, key)
						continue
					}
				case "values", "manifest", "manifests":
					switch raw := child.(type) {
					case string:
						child = digestYAML(raw)
					case []any:
						for i, entry := range raw {
							if doc, ok := entry.(string); ok {
								raw[i] = digestYAML(doc)
							}
						}
					}
				}
			}
			value[key] = digestValue(child, component)
		}
	case []any:
		for i, child := range value {
			value[i] = digestValue(child, component)
		}
	}

	return value
}

// digestYAML normalizes serialized values and manifests while retaining the
// order of documents and lists. An opaque string is retained as supplied.
func digestYAML(raw string) any {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(raw)))
	var docs []any
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return raw
		}
		data, err := yaml.YAMLToJSON(doc)
		if err != nil {
			return raw
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err != nil {
			return raw
		}
		if value != nil {
			docs = append(docs, value)
		}
	}
	if len(docs) == 1 {
		return docs[0]
	}
	if len(docs) > 1 {
		return docs
	}

	return raw
}
