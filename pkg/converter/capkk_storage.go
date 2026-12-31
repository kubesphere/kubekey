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
	"regexp"
	"strings"

	"github.com/cockroachdb/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/yaml"
)

const localChartValues = "storage_class.local.values"

var (
	// The legacy template joins registry, repository and tag with '/' and ':'.
	// The chart has independent string values for these same three segments.
	imageRegistry   = regexp.MustCompile(`^(?:[a-zA-Z0-9.-]+|\[[0-9a-fA-F:]+\])(?::[0-9]+)?(?:/[a-z0-9._-]+)*$`)
	imageRepository = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+|/)[a-z0-9]+)*$`)
	imageTag        = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
)

func (r *CAPKKConfigResult) migrateLocalStorage(cfg map[string]any) error {
	legacy, ok, err := unstructured.NestedMap(cfg, "sc", "local")
	if err != nil {
		return errors.Wrap(err, "read sc.local")
	}
	if !ok {
		// The ordinary legacy fields may already have been moved, leaving an
		// empty sc.local, but a missing sc.local needs no chart migration.
		return pruneLegacyStorage(cfg)
	}
	values := make(map[string]any)
	switch src := configValue(cfg, localChartValues).(type) {
	case nil:
	case string:
		if err := yaml.UnmarshalStrict([]byte(src), &values); err != nil {
			return errors.Wrapf(err, "read %s for sc.local migration", localChartValues)
		}
		if values == nil {
			values = make(map[string]any)
		}
	case map[string]any:
		values = src
	default:
		return errors.Errorf("%s must be a YAML object for sc.local migration", localChartValues)
	}

	// The legacy manifest always creates the StorageClass named "local".
	for _, field := range []struct {
		path  string
		value any
	}{
		{"hostpathClass.name", "local"},
		{"hostpathClass.enabled", true},
		{"hostpathClass.reclaimPolicy", "Delete"},
	} {
		if err := setLegacyChartValue(values, "sc.local", field.path, field.value); err != nil {
			return err
		}
	}
	for _, fields := range [][2]string{{"provisioner_image", "localpv.image"}, {"linux_utils_image", "helperPod.image"}} {
		image, found := legacy[fields[0]]
		if !found {
			continue
		}
		src := "sc.local." + fields[0]
		if err := migrateLegacyImage(values, src, fields[1], image); err != nil {
			return err
		}
		r.Migrations = append(r.Migrations, CAPKKConfigMigration{From: src, To: localChartValues + "." + fields[1], Value: image})
		unstructured.RemoveNestedField(cfg, "sc", "local", fields[0])
	}
	for _, field := range [][2]string{
		{"sc.local.path", "localpv.basePath"},
		{"sc.local.path", "hostpathClass.basePath"},
		{"sc.local.default", "hostpathClass.isDefaultClass"},
	} {
		canonical := strings.Replace(field[0], "sc.", "storage_class.", 1)
		// The core role already renders the canonical path/default into its
		// default values file. Prevent custom values from undoing that migration.
		if valuesValue := configValue(values, field[1]); valuesValue != nil && valuesValue != "" {
			if coreValue := configValue(cfg, canonical); coreValue != nil && !equalConfigValues(valuesValue, coreValue) {
				return errors.Errorf("conflicting fields %s (%s) and %s.%s", field[0], canonical, localChartValues, field[1])
			}
		}
	}
	if err := pruneLegacyStorage(cfg); err != nil {
		return err
	}
	data, err := json.Marshal(values)
	if err != nil {
		return errors.Wrapf(err, "encode %s for sc.local migration", localChartValues)
	}
	out, err := yaml.JSONToYAML(data)
	if err != nil {
		return errors.Wrapf(err, "render %s for sc.local migration", localChartValues)
	}
	if err := unstructured.SetNestedField(cfg, string(out), "storage_class", "local", "values"); err != nil {
		return errors.Wrapf(err, "set %s for sc.local migration", localChartValues)
	}

	return nil
}

func migrateLegacyImage(values map[string]any, src, dst string, value any) error {
	image, ok := value.(map[string]any)
	if !ok || len(image) != 3 {
		return errors.Errorf("%s cannot be migrated to %s.%s: expected registry, repository, and tag", src, localChartValues, dst)
	}
	for _, field := range []struct {
		name  string
		valid *regexp.Regexp
	}{
		{"registry", imageRegistry}, {"repository", imageRepository}, {"tag", imageTag},
	} {
		value, ok := image[field.name].(string)
		if !ok || !field.valid.MatchString(value) {
			return errors.Errorf("%s.%s cannot be expressed as a chart image field", src, field.name)
		}
		if err := setLegacyChartValue(values, src+"."+field.name, dst+"."+field.name, value); err != nil {
			return err
		}
	}
	if configValue(values, "globalImageRegistryOverride") == true &&
		configValue(values, "global.imageRegistry") != image["registry"] {
		return errors.Errorf("conflicting fields %s.registry and %s.global.imageRegistry", src, localChartValues)
	}
	return nil
}

func setLegacyChartValue(values map[string]any, src, dst string, value any) error {
	fields := strings.Split(dst, ".")
	current, found, err := unstructured.NestedFieldNoCopy(values, fields...)
	if err != nil {
		return errors.Wrapf(err, "migrate %s to %s.%s", src, localChartValues, dst)
	}
	if found && !equalConfigValues(current, value) {
		return errors.Errorf("conflicting fields %s and %s.%s", src, localChartValues, dst)
	}

	return unstructured.SetNestedField(values, value, fields...)
}

func pruneLegacyStorage(cfg map[string]any) error {
	if cfg["sc"] == nil {
		delete(cfg, "sc")
		return nil
	}
	sc, ok := cfg["sc"].(map[string]any)
	if !ok {
		return errors.New("sc must be an object")
	}
	for _, field := range []string{"local", "nfs"} {
		if value, ok := sc[field].(map[string]any); ok && len(value) == 0 {
			delete(sc, field)
		}
	}
	if len(sc) != 0 {
		return errors.New("sc contains settings without a known storage_class migration")
	}
	delete(cfg, "sc")

	return nil
}
