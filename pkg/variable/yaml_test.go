package variable

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"gopkg.in/yaml.v3"

	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/converter"
)

func TestProcessNode(t *testing.T) {
	testcases := []struct {
		name     string
		yamlStr  string
		expected map[string]any
	}{
		{
			name: "scalar value of map",
			yamlStr: `
name: alice
age: 30
`,
			expected: map[string]any{
				"name": "alice",
				"age":  int64(30),
			},
		},
		{
			name: "map value of map",
			yamlStr: `
user:
  name: alice
  age: 30
`,
			expected: map[string]any{
				"user": map[string]any{
					"name": "alice",
					"age":  int64(30),
				},
			},
		},
		{
			name: "scalar value of sequence",
			yamlStr: `
user:
  - alice
  - carol
`,
			expected: map[string]any{
				"user": []any{"alice", "carol"},
			},
		},
		{
			name: "map value of sequence",
			yamlStr: `
user:
  - name: carol
`,
			expected: map[string]any{
				"user": []any{map[string]any{"name": "carol"}},
			},
		},
		{
			name: "sequence of sequences",
			yamlStr: `
matrix:
  - [1, 2, 3]
  - [4, 5, 6]
`,
			expected: map[string]any{
				"matrix": []any{
					[]any{int64(1), int64(2), int64(3)},
					[]any{int64(4), int64(5), int64(6)},
				},
			},
		},
		{
			name: "deeply nested map and sequence",
			yamlStr: `
app:
  name: myapp
  env:
    - dev
    - staging
    - prod
  config:
    ports:
      - 80
      - 443
`,
			expected: map[string]any{
				"app": map[string]any{
					"name": "myapp",
					"env":  []any{"dev", "staging", "prod"},
					"config": map[string]any{
						"ports": []any{int64(80), int64(443)},
					},
				},
			},
		},
		{
			// Integers in the uint64 range (e.g. etcd member IDs from
			// `etcdctl member add -w json`) are encoded as plain !!int text
			// and must round-trip as uint64 instead of failing to parse.
			name: "uint64 range integer",
			yamlStr: `
id: 11734945144081438659
count: 9223372036854775808
`,
			expected: map[string]any{
				"id":    uint64(11734945144081438659),
				"count": uint64(9223372036854775808),
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			var node yaml.Node
			err := yaml.Unmarshal([]byte(tc.yamlStr), &node)
			if err != nil {
				t.Fatalf("failed to unmarshal YAML: %v", err)
			}

			if len(node.Content) == 0 {
				t.Fatalf("empty YAML content")
			}

			ctx := make(map[string]any)
			if err = processNode(ctx, node.Content[0]); err != nil {
				t.Fatalf("processNode failed: %v", err)
			}

			assert.Equal(t, tc.expected, ctx)
		})
	}
}

func TestProcessNodeOutOfRangeInt(t *testing.T) {
	// Integers beyond the uint64 range are resolved as !!float by yaml and
	// degrade to float64 instead of failing to parse.
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("id: 18446744073709551616000"), &node); err != nil {
		t.Fatalf("failed to unmarshal YAML: %v", err)
	}

	ctx := make(map[string]any)
	if err := processNode(ctx, node.Content[0]); err != nil {
		t.Fatalf("processNode failed: %v", err)
	}

	assert.Equal(t, float64(1.8446744073709552e+22), ctx["id"])
}

func TestCreateValueNodeUint64(t *testing.T) {
	node, err := CreateValueNode(uint64(11734945144081438659))
	if err != nil {
		t.Fatalf("CreateValueNode failed: %v", err)
	}

	assert.Equal(t, yaml.ScalarNode, node.Kind)
	assert.Equal(t, "!!int", node.Tag)
	assert.Equal(t, "11734945144081438659", node.Value)
}

// TestMergeRuntimeVariableWithUint64 simulates the register chain of
// `etcdctl member add -w json`: a uint64 member ID flows through
// ConvertMap2Node -> MergeRuntimeVariable -> parseYamlNode and must round-trip
// as uint64 instead of failing to parse or losing precision.
func TestMergeRuntimeVariableWithUint64(t *testing.T) {
	vv := &variable{
		value: &value{Hosts: map[string]host{"master02": {}}},
	}

	registerValue := map[string]any{
		_const.VariableItem: map[string]any{
			"stdout": map[string]any{
				"member": map[string]any{
					"ID":        uint64(11734945144081438659),
					"isLearner": true,
				},
			},
		},
	}
	node, err := converter.ConvertMap2Node(registerValue)
	assert.NoError(t, err)
	assert.NoError(t, MergeRuntimeVariable([]yaml.Node{node}, "master02")(vv))

	member := vv.value.Hosts["master02"].RuntimeVars[_const.VariableItem].(map[string]any)["stdout"].(map[string]any)["member"].(map[string]any)
	assert.Equal(t, uint64(11734945144081438659), member["ID"])
}
