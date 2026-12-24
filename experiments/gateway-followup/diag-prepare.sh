#!/bin/bash
# Dedicated, disconnected Debian VM. Only change the copies inside this fixture.
set -euo pipefail
umask 077
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test ! -e /run/extnat
grep -Fx 'for role in nat filter both; do' prepare.sh >/dev/null
grep -Fx "\$uid = 3200;" bootstrap.php >/dev/null
cat >roles.inc <<'EOF'
$roles += [
    'overview' => 'page-status-interfaces',
    'netstat' => 'page-diagnostics-netstat',
    'combined' => 'page-status-interfaces,page-diagnostics-netstat,page-filter-api,page-firewall-nat-portforward-edit',
    'single' => 'page-lab-read-ifconfig',
    'control' => 'page-all'
];
EOF
cat >ACL.xml <<'EOF'
<acl>
  <page-lab-read-ifconfig>
    <name>Lab read interface config</name>
    <patterns>
      <pattern>api/diagnostics/interface/get_interface_config</pattern>
    </patterns>
  </page-lab-read-ifconfig>
</acl>
EOF
sed -i '/^[$]uid = 3200;/e cat roles.inc' bootstrap.php
grep -q 'page-lab-read-ifconfig' bootstrap.php
sed -i 's/^for role in nat filter both; do/for role in nat filter both overview netstat combined single control; do/
s@^cp bootstrap.php /run/extnat/media/@cp bootstrap.php ACL.xml /run/extnat/media/@' prepare.sh
# No ACL is installed on the gateway in the first phase.
bash isolate.sh both
