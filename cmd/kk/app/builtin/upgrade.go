//go:build builtin
// +build builtin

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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"

	kubebuiltin "github.com/kubesphere/kubekey/v4/builtin"
	"github.com/kubesphere/kubekey/v4/cmd/kk/app/options/builtin"
)

// NewUpgradeCommand creates a new upgrade command that allows upgrading a cluster.
// It provides subcommands for upgrading the cluster and individual components.
func NewUpgradeCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade a Kubernetes cluster",
	}
	cmd.AddCommand(newUpgradeClusterCommand())
	// Standalone component upgrades: upgrade ONLY the named component, leaving the
	// Kubernetes control plane and other components untouched.
	cmd.AddCommand(newUpgradeComponentCommand("etcd", "etcd"))
	cmd.AddCommand(newUpgradeComponentCommand("cri", "cri"))
	cmd.AddCommand(newUpgradeComponentCommand("cni", "cni"))
	cmd.AddCommand(newUpgradeComponentCommand("storageclass", "storage_class"))

	return cmd
}

// newUpgradeClusterCommand creates a new command for upgrading a Kubernetes cluster.
// It uses the upgrade_cluster.yaml playbook to:
// - Upgrade Kubernetes control plane components using kubeadm upgrade
// - Upgrade kubelet on all nodes
// - Optionally upgrade cri, cni, storageclass and etcd when --all is set
func newUpgradeClusterCommand() *cobra.Command {
	// Initialize options for upgrading a cluster
	o := builtin.NewUpgradeClusterOptions()

	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Upgrade a Kubernetes cluster",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Complete the configuration and create a playbook for upgrading the cluster
			playbook, err := o.Complete(cmd, []string{"playbooks/upgrade_cluster.yaml"})
			if err != nil {
				return err
			}

			// Execute the playbook to upgrade the cluster. When the requested target
			// spans multiple minor versions, kk auto-steps the upgrade one minor at a
			// time (kubeadm only allows single-minor upgrades).
			return runClusterUpgrade(cmd.Context(), o, playbook)
		},
	}
	// Add all relevant flag sets to the command
	flags := cmd.Flags()
	for _, f := range o.Flags().FlagSets {
		flags.AddFlagSet(f)
	}

	return cmd
}

// newUpgradeComponentCommand creates a command that upgrades only a single component
// (e.g. `kk upgrade etcd`), leaving the Kubernetes control plane and other components
// untouched. It reuses the same upgrade_cluster.yaml playbook but presets OnlyComponent
// so that completeConfig disables the Kubernetes base and enables just this component.
func newUpgradeComponentCommand(name, compKey string) *cobra.Command {
	o := builtin.NewUpgradeClusterOptions()
	o.OnlyComponent = compKey

	cmd := &cobra.Command{
		Use:   name,
		Short: fmt.Sprintf("Upgrade only the %s component", name),
		RunE: func(cmd *cobra.Command, args []string) error {
			playbook, err := o.Complete(cmd, []string{"playbooks/upgrade_cluster.yaml"})
			if err != nil {
				return err
			}
			return o.Run(cmd.Context(), playbook)
		},
	}
	flags := cmd.Flags()
	for _, f := range o.Flags().FlagSets {
		flags.AddFlagSet(f)
	}
	// Component-only upgrades never touch the Kubernetes control plane, so the
	// cluster-level flags are meaningless (and --all would be silently ignored
	// because OnlyComponent takes precedence). Hide them to avoid confusion.
	_ = flags.MarkHidden("all")
	_ = flags.MarkHidden("with-kubernetes")

	return cmd
}

// runClusterUpgrade drives the cluster upgrade. For a multi-minor target it
// splits the upgrade into single-minor steps (using the embedded
// kube_upgrade_path) and runs the upgrade playbook once per step. For an
// adjacent or patch-only target it performs a single run, matching the legacy
// behavior.
func runClusterUpgrade(ctx context.Context, o *builtin.UpgradeClusterOptions, base *kkcorev1.Playbook) error {
	targetVer, _, err := unstructured.NestedString(o.Config.Value(), "kubernetes", "kube_version")
	if err != nil {
		return errors.Wrap(err, "read target kubernetes version")
	}
	if targetVer == "" {
		return errors.New("target kubernetes version is empty; set --with-kubernetes or kubernetes.kube_version in config")
	}
	targetMinor, err := kubebuiltin.MinorOfVersion(targetVer)
	if err != nil {
		return err
	}

	// Detect the currently installed cluster minor. If detection fails (e.g. the
	// cluster is unreachable), fall back to the legacy single-run behavior so we
	// do not regress existing upgrade flows that rely on the playbook precheck.
	currentMinor, derr := detectCurrentClusterMinor()
	if derr != nil {
		fmt.Fprintf(os.Stderr, "warning: could not detect current cluster version (%v); performing a single upgrade run\n", derr)
		return o.Run(ctx, base)
	}
	if targetMinor <= currentMinor {
		// Patch-only (same minor) or already-at/above target: single run.
		//
		// When every node already runs a kubelet at or above the target, there is
		// no Kubernetes work left. Handle that explicitly instead of running the
		// playbook and letting the precheck reject it:
		//   - without --all: the whole invocation is a no-op, so skip it.
		//   - with --all:    Kubernetes is done, but the wired components
		//                    (etcd/cri/cni/storage_class) may still lag their
		//                    target versions, so run the playbook with the
		//                    Kubernetes roles disabled and upgrade components only.
		atTarget, aerr := clusterNodesAtTarget(targetVer)
		if aerr != nil {
			// Cluster unreachable or node versions unreadable: keep the previous
			// behavior (single run) rather than guessing.
			fmt.Fprintf(os.Stderr, "warning: could not verify node kubelet versions (%v); performing a single upgrade run\n", aerr)
		} else if atTarget {
			if !o.UpgradeAllComponents {
				fmt.Fprintf(os.Stderr, "cluster is already at %s; nothing to upgrade (pass --all to upgrade components)\n", targetVer)
				return nil
			}
			if err := unstructured.SetNestedField(o.Config.Value(), false, "upgrade", "kubernetes"); err != nil {
				return errors.Wrapf(err, "failed to set %q to config", "upgrade.kubernetes")
			}
			fmt.Fprintf(os.Stderr, "cluster is already at %s; skipping Kubernetes and upgrading components only\n", targetVer)
		}
		return o.Run(ctx, base)
	}

	path, err := kubebuiltin.EffectiveKubeUpgradePath(o.Config.Value())
	if err != nil {
		return err
	}
	steps, err := kubebuiltin.ComputeUpgradeSteps(currentMinor, targetMinor, targetVer, path)
	if err != nil {
		return err
	}

	// Reject a terminal config that pins any component version below what an
	// intermediate hop requires: component upgrades are monotonic and cannot be
	// rolled back, so a downgrade across the auto-step path would fail at the
	// final hop.
	if err := kubebuiltin.ValidateTerminalVersions(kubebuiltin.BuiltinPlaybook, o.Config.Value(), steps); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "kk will auto-step the cluster upgrade across %d minor versions: %s\n", len(steps), strings.Join(steps, " -> "))
	for i, step := range steps {
		// isFinalHop tells whether this step is the end of the chain. The FINAL hop
		// (and any single-hop upgrade) keeps the terminal config's component version
		// fields untouched, honoring explicit user pins for the end state. Every
		// INTERMEDIATE hop strips those per-minor version fields instead, so the
		// defaults role re-derives them from roles/defaults/vars/v1.{hop}.yaml via
		// include_vars (monotonically increasing, e.g. etcd 3.5.6 -> 3.6.5). This
		// avoids the old bug where reusing the terminal config on the first hop
		// jumped etcd (and other components) straight to their terminal values.
		isFinalHop := i == len(steps)-1
		stepCfg, err := kubebuiltin.BuildUpgradeStepConfig(kubebuiltin.BuiltinPlaybook, o.Config.Value(), step, isFinalHop)
		if err != nil {
			return errors.Wrapf(err, "build step %d/%d config (-> %s)", i+1, len(steps), step)
		}
		stepCfgObj, err := buildStepConfigObject(stepCfg)
		if err != nil {
			return errors.Wrapf(err, "build step %d/%d config (-> %s)", i+1, len(steps), step)
		}

		// Each step runs the upgrade playbook as a standalone Playbook object.
		// The variable pipeline (pkg/variable) reads the config from
		// playbook.Spec.Config (a value snapshot), NOT the live o.Config pointer.
		// We must therefore carry the per-step config (kube_version set to the
		// current step's target, version fields stripped for intermediate hops)
		// and the inventory reference onto the per-step Playbook.
		pb := &kkcorev1.Playbook{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "upgrade-cluster-",
				Namespace:    o.Namespace,
				Annotations:  map[string]string{kkcorev1.BuiltinsProjectAnnotation: ""},
			},
			Spec: kkcorev1.PlaybookSpec{
				Playbook:     "playbooks/upgrade_cluster.yaml",
				Config:       *stepCfgObj,
				InventoryRef: base.Spec.InventoryRef,
			},
		}
		fmt.Fprintf(os.Stderr, "[%d/%d] upgrading cluster to %s ...\n", i+1, len(steps), step)
		if err := o.Run(ctx, pb); err != nil {
			return errors.Wrapf(err, "upgrade step %d/%d (-> %s) failed", i+1, len(steps), step)
		}
	}
	return nil
}

// buildStepConfigObject wraps a rebuilt per-hop config map back into a
// kkcorev1.Config that the variable pipeline can read. The variable sources read
// the config spec via Extension2Variables(Config.Spec), which decodes Config.Spec.Raw.
// We therefore marshal the per-hop map into Raw (and, for convenience, set Object
// to the same map) so the playbook sees the per-hop values as its config snapshot.
func buildStepConfigObject(cfg map[string]interface{}) (*kkcorev1.Config, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "marshal per-step config")
	}
	return &kkcorev1.Config{
		Spec: runtime.RawExtension{
			Raw:    raw,
			Object: &unstructured.Unstructured{Object: cfg},
		},
	}, nil
}

// clusterNodesAtTarget reports whether every node in the cluster already runs a
// kubelet at or above targetVer, i.e. whether a Kubernetes upgrade to targetVer
// has any work left to do. A node still below the target (including a same-minor
// patch bump, e.g. v1.34.1 -> v1.34.3) makes this return false so the upgrade
// proceeds normally. It returns an error when the cluster cannot be reached or
// the node list is unavailable, letting callers fall back to the plain single-run
// behavior instead of guessing.
func clusterNodesAtTarget(targetVer string) (bool, error) {
	cs, err := buildClientset()
	if err != nil {
		return false, err
	}
	return nodesAtTarget(cs, targetVer)
}

// nodesAtTarget reports whether every node already runs a kubelet at or above
// targetVer. A node still below the target (including a same-minor patch bump,
// e.g. v1.34.1 -> v1.34.3) makes this return false so the upgrade proceeds
// normally. An empty or unreadable kubelet version is not treated as evidence of
// being at target, so those cases fall through to the regular upgrade flow.
func nodesAtTarget(cs kubernetes.Interface, targetVer string) (bool, error) {
	nodes, err := cs.CoreV1().Nodes().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return false, errors.Wrap(err, "list nodes")
	}
	if len(nodes.Items) == 0 {
		return false, errors.New("no nodes found")
	}
	for i := range nodes.Items {
		kv := nodes.Items[i].Status.NodeInfo.KubeletVersion
		if kv == "" {
			return false, nil
		}
		if kubebuiltin.CompareVersionNumbers(kv, targetVer) < 0 {
			return false, nil
		}
	}
	return true, nil
}

// buildClientset builds a Kubernetes clientset from the standard kubeconfig
// loading rules (KUBECONFIG env, then ~/.kube/config).
func buildClientset() (kubernetes.Interface, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	cfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, &clientcmd.ConfigOverrides{})
	restCfg, err := cfg.ClientConfig()
	if err != nil {
		return nil, errors.Wrap(err, "build kubeconfig client config")
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, errors.Wrap(err, "build kubernetes clientset")
	}
	return cs, nil
}

// detectCurrentClusterMinor resolves the currently installed Kubernetes minor
// version from the target cluster, using the standard kubeconfig loading rules
// (KUBECONFIG env, then ~/.kube/config). It returns an error if the cluster is
// unreachable or the version cannot be parsed.
func detectCurrentClusterMinor() (int, error) {
	cs, err := buildClientset()
	if err != nil {
		return 0, err
	}
	// The auto-step path must never launch a hop that any node is more than one
	// minor behind, because kubeadm hard-rejects that ("kubelets ... too old").
	// Use the MINIMUM kubelet minor across the cluster as the path source: during
	// a half-upgrade where the control plane has already reached a higher minor
	// than lagging workers (e.g. apiserver v1.24 while some workers are still
	// v1.23), sourcing the path from the apiserver version would start one minor
	// above the lagging nodes and get stuck. Starting from the min node minor makes
	// the first hop the control-plane minor, where the idempotent apply guard
	// (upgrade-kubernetes role) skips kubeadm apply and reconciles the lagging
	// workers via "kubeadm upgrade node". Fall back to the apiserver (server)
	// version when the node list is unavailable.
	minMinor := -1
	if nodes, lerr := cs.CoreV1().Nodes().List(context.TODO(), metav1.ListOptions{}); lerr == nil {
		for i := range nodes.Items {
			m, merr := minorOfKubeletVersion(nodes.Items[i].Status.NodeInfo.KubeletVersion)
			if merr != nil {
				continue
			}
			if minMinor == -1 || m < minMinor {
				minMinor = m
			}
		}
	}
	if minMinor != -1 {
		return minMinor, nil
	}
	vi, err := cs.Discovery().ServerVersion()
	if err != nil {
		return 0, errors.Wrap(err, "discover server version")
	}
	// client-go reports the minor as a bare number string (e.g. "23"), and
	// recent servers may append a "+" (e.g. "34+"). Parse it directly rather
	// than via MinorOfVersion, which expects a "v1.23" style string.
	minorStr := strings.TrimSuffix(vi.Minor, "+")
	minor, err := strconv.Atoi(minorStr)
	if err != nil {
		return 0, errors.Wrapf(err, "parse server minor %q", vi.Minor)
	}
	return minor, nil
}

// minorOfKubeletVersion parses the integer minor from a node's kubelet version
// string (e.g. "v1.23.17" -> 23). It returns an error when the string cannot be
// parsed into an expected "v1.<minor>..." shape.
func minorOfKubeletVersion(ver string) (int, error) {
	parts := strings.Split(strings.TrimPrefix(ver, "v"), ".")
	if len(parts) < 2 {
		return 0, fmt.Errorf("parse kubelet version %q", ver)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, errors.Wrapf(err, "parse kubelet minor %q", parts[1])
	}
	return m, nil
}
