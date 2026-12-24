<?php
// Disposable PPPoE lab. Never install on a real device.
function proof_settings()
{
    $xml = \OPNsense\Core\Config::getInstance()->object();
    if ((string)$xml->interfaces->wan->if !== 'pppoe0' ||
        (string)$xml->interfaces->lan->ipaddr !== '192.0.2.1' ||
        !str_contains((string)shell_exec('/sbin/ifconfig vtnet0'), 'ether 52:54:00:00:77:00')) {
        return null;
    }
    return $xml->OPNsense->Proof ?? null;
}

function proof_endpoints($lease)
{
    if (in_array($lease, ['70', '71'], true)) {
        yield ['inet', "203.0.113.$lease", '198.51.100.10'];
        yield ['inet6', "2001:db8:90::$lease", 'fd12:3456::10'];
    }
}

function proof_firewall($fw)
{
    $s = proof_settings();
    if ($s === null) {
        return;
    }
    $fw->registerAnchor('proofC', 'rdr', 0, 'tail');
    $fw->registerAnchor('proofC', 'fw', 0, 'tail');
    foreach (proof_endpoints((string)$s->B) as [$af, $addr, $target]) {
        $base = ['interface' => 'wan', 'ipprotocol' => $af, 'protocol' => 'tcp',
            'from' => 'any', 'descr' => 'proofB'];
        $fw->registerForwardRule(650, $base + ['nordr' => false, 'to' => $addr,
            'to_port' => '18443', 'tag' => 'proofB', 'target' => $target,
            'local-port' => '443', 'natreflection' => 'disable']);
        $fw->registerFilterRule(2000000, $base + ['type' => 'pass', 'quick' => true,
            'direction' => 'in', 'to' => $target, 'to_port' => '443',
            'tagged' => 'proofB', 'label' => 'proofB_' . $af]);
    }
}
