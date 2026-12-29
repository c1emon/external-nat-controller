#!/bin/sh
# Run from the repository root with a native controller binary.
set -eu
unit=deploy/vm/external-nat-controller.service
example=deploy/vm/controller.env.example
grep -Fxq 'EnvironmentFile=/etc/external-nat/controller.env' "$unit"
grep -Fxq 'Environment=KUBECONFIG=/etc/external-nat/kubeconfig' "$unit"
grep -Fxq 'GATEWAY=' "$example"
grep -Fxq 'CONTROLLER_USER=' "$example"
grep -Fxq 'CLAIM_ACCESS=false' "$example"

# Read the simple ExecStart argument list without sourcing or evaluating files.
args=$(awk '
    /^ExecStart=/ {
        if ($1 != "ExecStart=/usr/local/bin/controller" || NF != 2 || $2 != "\\") exit 1
        active=1
        next
    }
    active {
        if ($1 !~ /^--/ || NF > 2 || (NF == 2 && $2 != "\\")) exit 1
        print $1
        if (NF == 1) active=0
    }
    END { if (active) exit 1 }
' "$unit")
for pair in namespace:NAMESPACE gateway:GATEWAY controller-user:CONTROLLER_USER claim-access:CLAIM_ACCESS; do
    key=${pair#*:}
    grep -q "^${key}=" "$example"
    printf '%s\n' "$args" | grep -Fxq -- "--${pair%:*}=\${$key}"
done
printf '%s\n' "$args" | grep -Fxq -- '--cert-dir=/etc/external-nat/tls'
printf '%s\n' "$args" | grep -Fxq -- '--health-address=127.0.0.1:8081'
printf '%s\n' "$args" | grep -Fxq -- '--metrics-address=127.0.0.1:8080'
set -f
set --
for arg in $args; do
    case "$arg" in
        '--claim-access=${CLAIM_ACCESS}') arg=--claim-access=false ;;
    esac
    set -- "$@" "$arg"
done
# The Go flag parser validates preceding options before handling --help.
bin/controller "$@" --help >/dev/null 2>&1
