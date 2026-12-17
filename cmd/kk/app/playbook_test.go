package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	kkcorev1alpha1 "github.com/kubesphere/kubekey/api/core/v1alpha1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/kubesphere/kubekey/v4/cmd/kk/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
)

func TestRunPlaybookCommand(t *testing.T) {
	for _, tc := range []struct {
		name      string
		host      string
		inventory bool
	}{
		{name: "localhost without inventory", host: "localhost"},
		{name: "ordinary inventory-backed playbook", host: "node", inventory: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const namespace, name = "test", "components"
			workdir := t.TempDir()
			project := filepath.Join(workdir, "components.yaml")
			require.NoError(t, os.WriteFile(project, fmt.Appendf(nil, `- hosts: %s
  gather_facts: false
  tasks:
    - name: Set component state
      set_fact:
        component_state: completed
`, tc.host), 0o600))

			gv, alpha := kkcorev1.SchemeGroupVersion, kkcorev1alpha1.SchemeGroupVersion
			pb := &kkcorev1.Playbook{
				TypeMeta:   metav1.TypeMeta{APIVersion: gv.String(), Kind: "Playbook"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: "test-uid"},
				Spec:       kkcorev1.PlaybookSpec{Playbook: project},
				Status:     kkcorev1.PlaybookStatus{Phase: kkcorev1.PlaybookPhaseRunning},
			}
			pb.Spec.Config.Spec.Raw = fmt.Appendf(nil, `{"work_dir":%q}`, workdir)
			inv := &kkcorev1.Inventory{
				TypeMeta:   metav1.TypeMeta{APIVersion: gv.String(), Kind: "Inventory"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
				Spec:       kkcorev1.InventorySpec{Hosts: kkcorev1.InventoryHost{tc.host: {}}},
			}
			if tc.inventory {
				pb.Spec.InventoryRef = &corev1.ObjectReference{Name: inv.Name, Namespace: inv.Namespace}
			}
			versions := []metav1.GroupVersionForDiscovery{
				{GroupVersion: gv.String(), Version: gv.Version},
				{GroupVersion: alpha.String(), Version: alpha.Version},
			}
			group := metav1.APIGroup{Name: gv.Group, Versions: versions, PreferredVersion: versions[0]}
			nsPath := fmt.Sprintf("/apis/%s/namespaces/%s", gv, namespace)
			playbookPath := nsPath + "/playbooks/" + name
			inventoryGets, statusPatches := 0, 0
			api := playbookRoundTripper(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch r.Method + " " + r.URL.Path {
				case "GET /api":
					response = metav1.APIVersions{Versions: []string{"v1"}}
				case "GET /api/v1":
					response = metav1.APIResourceList{GroupVersion: "v1"}
				case "GET /apis":
					response = metav1.APIGroupList{Groups: []metav1.APIGroup{group}}
				case "GET /apis/" + gv.Group:
					response = group
				case "GET /apis/" + gv.String():
					response = metav1.APIResourceList{GroupVersion: gv.String(), APIResources: []metav1.APIResource{
						{Name: "playbooks", Kind: "Playbook", Namespaced: true},
						{Name: "playbooks/status", Kind: "Playbook", Namespaced: true},
						{Name: "inventories", Kind: "Inventory", Namespaced: true},
					}}
				case "GET " + playbookPath:
					response = pb
				case "GET " + nsPath + "/inventories/" + name:
					inventoryGets++
					response = inv
				case "PATCH " + playbookPath + "/status":
					var patch struct{ Status json.RawMessage }
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						return nil, err
					}
					if err := json.Unmarshal(patch.Status, &pb.Status); err != nil {
						return nil, err
					}
					statusPatches++
					response = pb
				default:
					return nil, fmt.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewEncoder(w).Encode(response); err != nil {
					return nil, err
				}
				return w.Result(), nil
			})

			cfg := &rest.Config{Host: "http://playbook.test", Transport: api}
			require.NoError(t, runPlaybookCommand(t.Context(), &options.PlaybookOptions{Name: name, Namespace: namespace}, cfg))
			if tc.inventory {
				require.Positive(t, inventoryGets)
			} else {
				require.Zero(t, inventoryGets)
			}
			require.Equal(t, 1, statusPatches)
			require.Equal(t, kkcorev1.PlaybookPhaseSucceeded, pb.Status.Phase)
			require.EqualValues(t, 1, pb.Status.Statistics.Success)
			tasks, err := filepath.Glob(filepath.Join(workdir, _const.RuntimeDir, alpha.Group, alpha.Version, "tasks", namespace, "*"))
			require.NoError(t, err)
			require.Len(t, tasks, 1)
			task, err := os.ReadFile(tasks[0])
			require.NoError(t, err)
			require.Contains(t, string(task), "Set component state")
			require.Contains(t, string(task), tc.host)
		})
	}
}

type playbookRoundTripper func(*http.Request) (*http.Response, error)

func (f playbookRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
