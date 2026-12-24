#!/bin/bash
# Disposable offline Debian VM only, after the isolated topology is up.
set -eo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -d /run/extnat
test -e /run/netns/client
test ! -e qemu.pid
test ! -e vy.img
test ! -e vmlinuz
test ! -e initrd.img
test ! -e /run/extnat/vyk
test ! -e /run/extnat/vycd.iso
echo 'ed8184f90b56282b5ed61c6300b7b4d801cd94c7245bcdf6e310211ce22819f7  vy.iso' | sha256sum -c -
mkdir installer
mount -o loop,ro vy.iso installer
trap 'umount installer' EXIT
cp -L installer/live/{initrd.img,vmlinuz} .
umount installer
trap - EXIT
set -euo pipefail
umask 077
r=/run/extnat
mkdir "$r/vycd"
openssl rand -hex 24 > "$r/vyk"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout "$r/vyt.key" -out "$r/vyt.crt" -subj /CN=vy.lab -addext subjectAltName=DNS:vy.lab 2>/dev/null
cat >"$r/vycd/setup" <<EOF
#!/bin/vbash
source /opt/vyatta/etc/functions/script-template
configure
set interfaces ethernet eth0 address '203.0.113.1/24'
set interfaces ethernet eth0 address '2001:db8:2::1/64'
set interfaces ethernet eth1 address '192.0.2.1/24'
set interfaces ethernet eth1 address '2001:db8:1::1/64'
set interfaces ethernet eth2 address '10.77.3.1/24'
set interfaces ethernet eth2 address '2001:db8:3::1/64'
set protocols static route 198.51.100.0/24 next-hop 10.77.3.2
set protocols static route6 2001:db8:4::/64 next-hop 2001:db8:3::2
set pki certificate lab certificate '$(sed '/^---/d' "$r/vyt.crt" | tr -d '\n')'
set pki certificate lab private key '$(sed '/^---/d' "$r/vyt.key" | tr -d '\n')'
set service https certificates certificate lab
set service https listen-address 192.0.2.1
set service https api keys id lab key '$(cat "$r/vyk")'
set service https api rest
commit
save
exit
EOF
xorriso -as mkisofs -quiet -R -J -o "$r/vycd.iso" "$r/vycd/"
truncate -s 8G vy.img
sed -e 's/nano.img/vy.img/g' -e 's/ -cdrom lab.iso/ -cdrom \/run\/extnat\/vycd.iso/' -e 's/boot.log/vy.log/' boot.sh > vyboot
sed -e 's@ -cdrom /run/extnat/vycd.iso@ -cdrom vy.iso -kernel vmlinuz -initrd initrd.img -append "boot=live components hostname=vyos username=live nopersistence noautologin nonetworking union=overlay console=tty0 console=ttyS0,115200 net.ifnames=0 biosdevname=0"@' -e 's/vy.log/install.log/' vyboot > vyinstall
bash -n vyinstall; bash -n vyboot
bash vyinstall
