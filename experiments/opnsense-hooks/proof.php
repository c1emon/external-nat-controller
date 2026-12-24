<?php
// CLI fixture, run on the nested guest only. No arbitrary rule input.
if (PHP_SAPI !== 'cli' || !is_file('/root/proof.php')) {
    exit(1);
}
require_once 'config.inc';
require_once '/usr/local/etc/inc/plugins.inc.d/proof.inc';
$s = proof_settings();
if ($s === null) {
    exit(2);
}
if ($argc === 3 && in_array($argv[1], ['B', 'C'], true) &&
    in_array($argv[2], ['off', '70', '71'], true)) {
    $s->{$argv[1]} = $argv[2];
    \OPNsense\Core\Config::getInstance()->save('Disposable proof');
    echo "saved\n";
} elseif ($argc === 2 && $argv[1] === 'load') {
    $rdr = $filter = '';
    $lease = (string)$s->C;
    if (!in_array($lease, ['off', '70', '71'], true)) {
        exit(3);
    }
    foreach (proof_endpoints($lease) as [$af, $addr, $target]) {
        $rdr .= "rdr on pppoe0 $af proto tcp from any to $addr port 19443 tag proofC -> $target port 443\n";
        $filter .= "pass in quick on pppoe0 $af proto tcp from any to $target port 443 tagged proofC keep state label \"proofC_$af\"\n";
    }
    $file = tempnam('/tmp', 'proof');
    try {
        if (file_put_contents($file, $rdr . $filter) !== strlen($rdr . $filter)) {
            throw new RuntimeException('Short write');
        }
        foreach (['-nf', '-f'] as $arg) {
            passthru('/sbin/pfctl -a proofC ' . $arg . ' ' . escapeshellarg($file), $rc);
            if ($rc !== 0) {
                break;
            }
        }
    } finally {
        unlink($file);
    }
    exit($rc);
} elseif ($argc === 1) {
    echo "B=$s->B C=$s->C\n";
} else {
    exit(4);
}
