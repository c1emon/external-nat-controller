#!/bin/bash
# Pin the disposable VM's self-signed certificate using its local serial console.
set -euo pipefail
cd /root/lab
umask 077
test "$(ls /sys/class/net)" = lo
expected=$(awk '/HTTPS: SHA256 /{v=$0;sub(/^.*SHA256 /,"",v);getline;v=v $0} END {gsub(/[^0-9A-Fa-f]/,"",v);print toupper(v)}' boot.log)
test ${#expected} = 64
candidate=$(mktemp /run/extnat/cert.XXXXXX)
trap '[[ ! -f "$candidate" ]] || unlink "$candidate"' EXIT
ip netns exec client openssl s_client -connect 192.0.2.1:443 -servername OPNsense.internal </dev/null 2>/dev/null | openssl x509 -out "$candidate"
actual=$(openssl x509 -in "$candidate" -noout -fingerprint -sha256 | cut -d= -f2 | tr -d :)
test "$actual" = "$expected" || { echo "Unexpected server certificate" >&2; exit 1; }
mv "$candidate" /run/extnat/lab.crt
echo "Serial console and TLS certificate match"
