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

import "strings"

// expandTildePath replaces a leading "~" or "~/" with home. Other paths,
// including the "~user" form, are returned unchanged.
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
