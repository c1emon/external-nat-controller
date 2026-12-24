#!/bin/bash
# Run only inside a new, disconnected Incus guest after preparing the images.
set -euo pipefail
umask 077
cd /root/lab
test "$(ls /sys/class/net)" = lo
test -c /dev/kvm
test -x ./echoctl
test ! -e lab.iso
mkdir -m 700 /run/extnat /run/extnat/media
cp bootstrap.php /run/extnat/media/
# Plaintext lab credentials never leave this VM's tmpfs.
for role in nat filter both; do
    key=$(openssl rand -hex 32)
    secret=$(openssl rand -hex 32)
    printf 'machine OPNsense.internal login %s password %s\n' "$key" "$secret" > /run/extnat/"$role".netrc
    hash=$(printf '%s\n' "$secret" | openssl passwd -6 -stdin)
    printf '%s|%s\n' "$key" "$hash" > /run/extnat/media/"$role".hash
    unset key secret hash
done
xorriso -as mkisofs -quiet -R -J -o /run/extnat/lab.iso /run/extnat/media/
ln -s /run/extnat/lab.iso lab.iso
# Use RFC 5737 addresses for the API lab. Only edit a VM-local copy.
sed 's/11\.0\.0\./203.0.113./g' topology.sh > api-topology.sh
bash api-topology.sh
