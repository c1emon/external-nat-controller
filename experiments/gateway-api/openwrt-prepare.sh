#!/bin/bash
# Disposable offline Debian VM only, after the isolated topology is up.
set -eo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -d /run/extnat
test -e /run/netns/client
test ! -e qemu.pid
test ! -e /run/extnat/ow.pass
test ! -e mnt
test ! -e ow.img
echo '968ef1e1c9aaa312048a13f175c9fe98de758b304fffa08cb9e61e182fca4821  ow.gz' | sha256sum -c -
gzip -dc ow.gz >ow.img
sfdisk -J ow.img | jq -e '.partitiontable.partitions[1]|(.start==33792 and .size==212992)' >/dev/null
mkdir -p mnt
sed -e 's/nano.img/ow.img/g' -e 's/ -cdrom lab.iso//' -e 's/boot.log/ow.log/' boot.sh >owboot
set -euo pipefail
umask 077
mount -o loop,offset=$((33792*512)),sizelimit=$((212992*512)) ow.img mnt
trap 'umount mnt' EXIT
grep -q '25.12.7' mnt/etc/openwrt_release
test ! -e mnt/etc/config/network
cat >mnt/etc/config/network <<'EOF'
config interface 'loopback'
 option device 'lo'
 option proto 'static'
 option ipaddr '127.0.0.1'
 option netmask '255.0.0.0'
config interface 'wan'
 option device 'eth0'
 option proto 'static'
 option ipaddr '203.0.113.1/24'
 option ip6addr '2001:db8:2::1/64'
config interface 'lan'
 option device 'eth1'
 option proto 'static'
 option ipaddr '192.0.2.1/24'
 option ip6addr '2001:db8:1::1/64'
config interface 'inside'
 option device 'eth2'
 option proto 'static'
 option ipaddr '10.77.3.1/24'
 option ip6addr '2001:db8:3::1/64'
config route
 option interface 'inside'
 option target '198.51.100.0/24'
 option gateway '10.77.3.2'
config route6
 option interface 'inside'
 option target '2001:db8:4::/64'
 option gateway '2001:db8:3::2'
EOF
sed -i "/list.*network.*'lan'/a list network 'inside'" mnt/etc/config/firewall
grep -q "list network 'inside'" mnt/etc/config/firewall
openssl rand -hex 32 >/run/extnat/ow.pass
h=$(openssl passwd -6 -stdin </run/extnat/ow.pass)
cat >>mnt/etc/config/rpcd <<EOF

config login
 option username 'natlab'
 option password '$h'
 list read 'natlab'
 list write 'natlab'
EOF
cat >mnt/usr/share/rpcd/acl.d/natlab.json <<'EOF'
{"natlab":{"description":"isolated API lab","read":{"ubus":{"uci":["get","changes"],"file":["exec"],"network.interface.wan":["status"]},"uci":["firewall"],"file":{"/usr/sbin/nft --terse --json list ruleset":["exec"]}},"write":{"ubus":{"uci":["add","set","delete","apply","confirm","revert","commit","rollback"]},"uci":["firewall"]}}}
EOF
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout mnt/etc/uhttpd.key -out mnt/etc/uhttpd.crt -subj /CN=ow.lab -addext subjectAltName=DNS:ow.lab 2>/dev/null
cp mnt/etc/uhttpd.crt /run/extnat/ow.crt
umount mnt
trap - EXIT
bash owboot
