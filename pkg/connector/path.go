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

package connector

import (
	"context"
	"strings"

	"github.com/cockroachdb/errors"
)

// homeResolver is implemented by connectors that run commands for a configured
// user and can therefore resolve that user's home directory on the target host.
// It is an optional capability: connectors without a notion of a user home do
// not implement it and keep the original path handling.
type homeResolver interface {
	// UserHomeDir returns the home directory of the connector's configured user.
	UserHomeDir(ctx context.Context) (string, error)
}

// expandTildePath resolves a leading "~" or "~/" in dst against home. Paths
// that do not start with "~" or "~/", including the "~user" form, are returned
// unchanged.
func expandTildePath(dst, home string) string {
	switch {
	case dst == "~":
		return home
	case strings.HasPrefix(dst, "~/"):
		return strings.TrimSuffix(home, "/") + "/" + strings.TrimPrefix(dst, "~/")
	default:
		return dst
	}
}

// resolveDestinationHome expands a leading "~" or "~/" in dest using the home
// directory of the connector's configured user. When the connector cannot
// resolve a user home, dest is returned unchanged.
func resolveDestinationHome(ctx context.Context, conn Connector, dest string) (string, error) {
	if dest != "~" && !strings.HasPrefix(dest, "~/") {
		return dest, nil
	}
	resolver, ok := conn.(homeResolver)
	if !ok {
		return dest, nil
	}
	home, err := resolver.UserHomeDir(ctx)
	if err != nil {
		return "", errors.Wrapf(err, "failed to resolve home directory for destination %q", dest)
	}
	if home == "" {
		return "", errors.Errorf("connector user home directory is empty for destination %q", dest)
	}
	return expandTildePath(dest, home), nil
}
