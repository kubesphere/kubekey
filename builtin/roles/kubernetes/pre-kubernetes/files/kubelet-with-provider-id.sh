#!/bin/sh
# kubeadm may already pass provider-id through KUBELET_KUBEADM_ARGS.
set -eu

expected=${1#--provider-id=}
shift
if [ -z "$expected" ]; then
    echo 'IdentityConflict: bound provider ID is missing' >&2
    exit 1
fi

check_provider_id() {
    if [ "$1" != "$expected" ]; then
        echo 'IdentityConflict: kubelet arguments conflict with the bound provider ID' >&2
        exit 1
    fi
}

needs_value=false
for arg do
    shift
    if [ "$needs_value" = true ]; then
        check_provider_id "$arg"
        needs_value=false
    else
        case "$arg" in
            --provider-id) needs_value=true ;;
            --provider-id=*) check_provider_id "${arg#*=}" ;;
            *) set -- "$@" "$arg" ;;
        esac
    fi
done
[ "$needs_value" = false ] || check_provider_id ""

exec /usr/local/bin/kubelet "$@" "--provider-id=$expected"
