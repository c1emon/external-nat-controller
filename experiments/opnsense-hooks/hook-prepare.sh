#!/bin/bash
# Run only on fresh disconnected Debian, with private copies of the lab scripts.
set -euo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test ! -e /run/extnat
grep -Fx 'cp bootstrap.php /run/extnat/media/' prepare.sh >/dev/null
test "$(grep -c '^[$]cfg->save(' bootstrap.php)" = 1
sed -i '/^cp bootstrap.php /a cp proof.inc proof.php show.sh /run/extnat/media/' prepare.sh
cat >>pppoe.php <<'PHP'
if (isset($xml->OPNsense->Proof)) {
    exit("existing test data\n");
}
$xml->OPNsense->Proof->B = 'off';
$xml->OPNsense->Proof->C = 'off';
PHP
bash isolate.sh pppoe
bash dial.sh 70
