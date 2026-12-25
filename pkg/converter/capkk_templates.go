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
	"maps"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
)

// mergeComponentTemplates accepts only unambiguous shared settings. The
// cluster's explicit choices take precedence over conflicting old templates.
func (r *CAPKKConfigResult) mergeComponentTemplates(templates map[string]map[string]any, overrides map[string]any, in CAPKKConfigInput) (map[string]any, error) {
	cfg := make(map[string]any)
	if len(templates) == 0 {
		return cfg, nil
	}
	selected := make(map[string]any)
	mergeConfig(selected, overrides)
	if len(in.PodCIDRs) != 0 || len(in.ServiceCIDRs) != 0 {
		network := make(map[string]any)
		if len(in.PodCIDRs) != 0 {
			network["pod_cidr"] = strings.Join(in.PodCIDRs, ",")
		}
		if len(in.ServiceCIDRs) != 0 {
			network["service_cidr"] = strings.Join(in.ServiceCIDRs, ",")
		}
		mergeConfig(selected, map[string]any{"cni": network})
	}
	origins := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(templates)) {
		report := &CAPKKConfigResult{}
		template, err := report.normalizeOverrides(templates[name])
		if err != nil {
			return nil, errors.Wrapf(err, "read component settings from template %q", name)
		}
		for _, section := range []string{"cni", "storage_class"} {
			if value, ok := template[section]; ok {
				if err := mergeTemplateSettings(cfg, map[string]any{section: value}, selected, "", name, origins); err != nil {
					return nil, err
				}
			}
		}
		for _, migration := range report.Migrations {
			if strings.HasPrefix(migration.To, "cni.") || strings.HasPrefix(migration.To, "storage_class.") {
				migration.From = name + ":" + migration.From
				r.Migrations = append(r.Migrations, migration)
			}
		}
	}

	return cfg, nil
}

func mergeTemplateSettings(dst, src, selected map[string]any, prefix, template string, origins map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(src)) {
		value := src[key]
		field := prefix + key
		have, exists := dst[key]
		choice, chosen := selected[key]
		choiceMap, choiceIsMap := choice.(map[string]any)
		valueMap, valueIsMap := value.(map[string]any)
		haveMap, haveIsMap := have.(map[string]any)
		if chosen && (!choiceIsMap || !valueIsMap || exists && !haveIsMap) {
			continue
		}

		if valueIsMap && (!exists || haveIsMap) {
			if !exists {
				haveMap = make(map[string]any)
				dst[key], origins[field] = haveMap, template
			}
			if err := mergeTemplateSettings(haveMap, valueMap, choiceMap, field+".", template, origins); err != nil {
				return err
			}
			continue
		}
		if !exists {
			dst[key], origins[field] = value, template
			continue
		}
		if key == "values" {
			// Helm values may have been provided as YAML by one template.
			if raw, ok := value.(string); ok {
				value = digestYAML(raw)
			}
			if raw, ok := have.(string); ok {
				have = digestYAML(raw)
			}
		}
		if !equalConfigValues(have, value) {
			return errors.Errorf("templates %q and %q disagree on %s; select an explicit cluster value", origins[field], template, field)
		}
	}

	return nil
}
