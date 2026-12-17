package app

import (
	"context"
	"path/filepath"

	"github.com/cockroachdb/errors"
	kkcorev1 "github.com/kubesphere/kubekey/api/core/v1"
	"github.com/spf13/cobra"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubesphere/kubekey/v4/cmd/kk/app/options"
	_const "github.com/kubesphere/kubekey/v4/pkg/const"
	"github.com/kubesphere/kubekey/v4/pkg/manager"
	"github.com/kubesphere/kubekey/v4/pkg/proxy"
)

func newPlaybookCommand() *cobra.Command {
	o := options.NewPlaybookOptions()

	cmd := &cobra.Command{
		Use:   "playbook",
		Short: "Execute a playbook in Kubernetes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := ctrl.GetConfig()
			if err != nil {
				return errors.Wrap(err, "failed to get restconfig")
			}
			return runPlaybookCommand(cmd.Context(), o, cfg)
		},
	}
	fs := cmd.Flags()
	for _, f := range o.Flags().FlagSets {
		fs.AddFlagSet(f)
	}

	return cmd
}

func runPlaybookCommand(ctx context.Context, o *options.PlaybookOptions, cfg *rest.Config) error {
	kubeclient, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: _const.Scheme})
	if err != nil {
		return errors.Wrap(err, "failed to create client")
	}

	playbook := &kkcorev1.Playbook{}
	if err := kubeclient.Get(ctx, ctrlclient.ObjectKey{Name: o.Name, Namespace: o.Namespace}, playbook); err != nil {
		return errors.Wrap(err, "failed to get playbook")
	}
	if playbook.Status.Phase != kkcorev1.PlaybookPhaseRunning {
		klog.InfoS("playbook is not running, skip", "playbook", ctrlclient.ObjectKeyFromObject(playbook))
		return nil
	}

	inventory := &kkcorev1.Inventory{}
	if ref := playbook.Spec.InventoryRef; ref != nil {
		if err := kubeclient.Get(ctx, ctrlclient.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, inventory); err != nil {
			return errors.Wrap(err, "failed to get inventory")
		}
	}

	cfg = rest.CopyConfig(cfg)
	if err := proxy.RestConfig(filepath.Join(_const.GetWorkdirFromConfig(playbook.Spec.Config), _const.RuntimeDir), cfg); err != nil {
		return err
	}
	proxyclient, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: _const.Scheme})
	if err != nil {
		return errors.Wrap(err, "failed to create proxy client")
	}
	return manager.NewCommandManager(manager.CommandManagerOptions{
		Playbook:  playbook,
		Inventory: inventory,
		Client:    proxyclient,
	}).Run(ctx)
}
