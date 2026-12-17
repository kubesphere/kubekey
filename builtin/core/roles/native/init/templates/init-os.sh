#!/usr/bin/env bash

# Copyright 2020 The KubeSphere Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# ------------------------ 1. Disable Swap and SELinux -----------------------
swapoff -a
sed -i /^[^#]*swap*/s/^/\#/g /etc/fstab

# See https://github.com/kubernetes/website/issues/14457
if [ -f /etc/selinux/config ]; then
  sed -ri 's/SELINUX=enforcing/SELINUX=disabled/' /etc/selinux/config
fi
# for ubuntu: sudo apt install selinux-utils
# for centos: yum install selinux-policy
if command -v setenforce &> /dev/null
then
  setenforce 0
  getenforce
fi

# ------------------------ 2. Network Settings (Sysctl) ------------------------

# Write a self-contained drop-in instead of editing /etc/sysctl.conf. The "zz-"
# prefix sorts it after every other sysctl.d file, including the
# /etc/sysctl.d/99-sysctl.conf symlink some distributions ship to keep
# /etc/sysctl.conf in the boot sequence, so for the keys written here KubeKey
# wins. The file is rewritten in full on every run, which makes the step
# idempotent and leaves /etc/sysctl.conf untouched.
mkdir -p /etc/sysctl.d
cat > /etc/sysctl.d/zz-kubekey.conf <<'EOF'
# Managed by KubeKey. Configure native.sysctl in the KubeKey config instead of
# editing this file: it is rewritten whenever the node is initialized.
# Parameters required by Kubernetes come from cluster_require.required_sysctl
# and are written last so they cannot be overridden by user configuration.
{{- range $key, $value := .native.sysctl | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- if .internal_ipv4 | empty | not }}
{{- range $key, $value := .native.sysctl_ipv4 | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- end }}
{{- if .internal_ipv6 | empty | not }}
{{- range $key, $value := .native.sysctl_ipv6 | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- end }}
# Required by Kubernetes (read-only)
{{- range $key, $value := .cluster_require.required_sysctl.all | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- range $key, $value := .cluster_require.required_sysctl.ipv4 | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- range $key, $value := .cluster_require.required_sysctl.ipv6 | default dict }}
{{ $key }} = {{ $value }}
{{- end }}
{{- if .security_enhancement }}
kernel.panic = 10
kernel.panic_on_oops = 1
{{- end }}
EOF

# ------------------------ 3. Security Limit ------------------------------------

# ulimit
# NOTE: the settings below are written to /etc/security/limits.d/99-kube.conf,
# which is a PAM mechanism. They ONLY take effect for login sessions (SSH,
# console, su, cron) and processes started from such sessions.
# systemd-managed services (containerd, kubelet, kube-proxy, ...) IGNORE these
# values; they are governed by the LimitNOFILE=/LimitNPROC= directives in their
# own unit files (or the systemd default). Therefore these limits do NOT
# propagate into containers, and changing them will NOT affect in-container
# processes such as compute-server. To adjust the file-descriptor limit that
# containers inherit, modify the container runtime's systemd unit instead
# (cri.containerd.limit_nofile). The values come from native.limits.
cat << 'EOF' | tee /etc/security/limits.d/99-kube.conf
{{- range $key, $value := .native.limits }}
* {{ $key }} {{ $value }}
{{- end }}
{{- range $key, $value := .native.limits }}
root {{ $key }} {{ $value }}
{{- end }}
EOF

# ------------------------ 4. Firewall Configurations ---------------------------

systemctl stop firewalld 1>/dev/null 2>/dev/null
systemctl disable firewalld 1>/dev/null 2>/dev/null
systemctl stop ufw 1>/dev/null 2>/dev/null
systemctl disable ufw 1>/dev/null 2>/dev/null

# ------------------------ 5. System Module Settings ----------------------------

modinfo br_netfilter > /dev/null 2>&1
if [ $? -eq 0 ]; then
   modprobe br_netfilter
   mkdir -p /etc/modules-load.d
   echo 'br_netfilter' > /etc/modules-load.d/kubekey-br_netfilter.conf
fi

modinfo overlay > /dev/null 2>&1
if [ $? -eq 0 ]; then
   modprobe overlay
   echo 'overlay' >> /etc/modules-load.d/kubekey-br_netfilter.conf
fi

# ------------------------ 6. IPTables and Connection Tracking -----------------

modprobe ip_vs
modprobe ip_vs_rr
modprobe ip_vs_wrr
modprobe ip_vs_sh

cat > /etc/modules-load.d/kube_proxy-ipvs.conf <<EOF
ip_vs
ip_vs_rr
ip_vs_wrr
ip_vs_sh
EOF

modprobe nf_conntrack_ipv4 1>/dev/null 2>/dev/null
if [ $? -eq 0 ]; then
   echo 'nf_conntrack_ipv4' >> /etc/modules-load.d/kube_proxy-ipvs.conf
else
   modprobe nf_conntrack
   echo 'nf_conntrack' >> /etc/modules-load.d/kube_proxy-ipvs.conf
fi

# Apply the drop-in only after the modules above are loaded: parameters such as
# net.bridge.bridge-nf-call-iptables only exist once br_netfilter is in place.
sysctl -p /etc/sysctl.d/zz-kubekey.conf


{{- if not (.native.node_only | default false) }}
# ------------------------ 7. Local Host DNS Configuration ---------------------

for dnsFile in {{ .native.localDNS | join " " }}; do
   sed -i '/# kubekey hosts BEGIN/,/# kubekey hosts END/d' $dnsFile
   # During a cluster upgrade the control_plane_endpoint DNS must NOT be touched:
   # it is already correct from the create pipeline (control plane -> 127.0.0.1,
   # worker -> init_kubernetes_node real IP). Deleting the block here would leave
   # every node with no resolvable control_plane_endpoint, breaking
   # 'kubeadm upgrade node' on workers (single-APIServer topology).
   {{- if not (.upgrade.kubernetes | default false) }}
   sed -i '/# kubekey kubernetes control_plane_endpoint BEGIN/,/# kubekey kubernetes control_plane_endpoint END/d' $dnsFile
   sed -i '/# kubekey image_registry control_plane_endpoint BEGIN/,/# kubekey image_registry control_plane_endpoint END/d' $dnsFile
   {{- end }}
   awk 'NF{blank=0} !NF{blank++} blank<2' $dnsFile > tmp && mv tmp $dnsFile

   cat >>$dnsFile<<EOF
# kubekey hosts BEGIN
# kubernetes hosts
{{- range .groups.k8s_cluster | default list }}
  {{- $hostname := index $.hostvars . "hostname" -}}
  {{- $clusterName := $.kubernetes.cluster_name | default "kubekey" -}}
  {{- $dnsDomain := $.kubernetes.networking.dns_domain | default "cluster.local" -}}
  {{- if (index $.hostvars . "internal_ipv4") | empty | not }}
{{ index $.hostvars . "internal_ipv4" }} {{ $hostname }} {{ printf "%s.%s" $hostname $clusterName }} {{ printf "%s.%s.%s" $hostname $clusterName $dnsDomain }}
  {{- end }}
  {{- if (index $.hostvars . "internal_ipv6") | empty | not }}
{{ index $.hostvars . "internal_ipv6" }} {{ $hostname }} {{ printf "%s.%s" $hostname $clusterName }} {{ printf "%s.%s.%s" $hostname $clusterName $dnsDomain }}
  {{- end }}
{{- end }}
# etcd hosts
{{- range .groups.etcd | default list }}
  {{- if (index $.hostvars . "internal_ipv4") | empty | not }}
{{ index $.hostvars . "internal_ipv4" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
  {{- if (index $.hostvars . "internal_ipv6") | empty | not }}
{{ index $.hostvars . "internal_ipv6" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
{{- end }}
# image registry hosts
{{- range .groups.image_registry | default list }}
  {{- if (index $.hostvars . "internal_ipv4") | empty | not }}
{{ index $.hostvars . "internal_ipv4" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
  {{- if (index $.hostvars . "internal_ipv6") | empty | not }}
{{ index $.hostvars . "internal_ipv6" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
{{- end }}
# nfs hosts
{{- range .groups.nfs | default list }}
  {{- if (index $.hostvars . "internal_ipv4") | empty | not }}
{{ index $.hostvars . "internal_ipv4" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
  {{- if (index $.hostvars . "internal_ipv6") | empty | not }}
{{ index $.hostvars . "internal_ipv6" }} {{ index $.hostvars . "hostname" }}
  {{- end }}
{{- end }}
# kubekey hosts END
EOF

done
{{- end }}

sync
echo 3 > /proc/sys/vm/drop_caches
