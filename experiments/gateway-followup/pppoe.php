<?php
// Include from bootstrap.php on the one-shot lab ISO, before its sole save.
if (PHP_SAPI !== 'cli' || !isset($xml, $cfg) || !is_file('/mnt/both.hash')
    || (string)$xml->interfaces->wan->if !== 'vtnet0' || isset($xml->ppps->ppp)
    || !str_contains((string)shell_exec('/sbin/ifconfig vtnet0'), 'ether 52:54:00:00:77:00')) {
    exit("Unexpected lab configuration\n");
}
$wan = $xml->interfaces->wan;
unset($wan->subnet, $wan->subnetv6);
$wan->if = 'pppoe0';
$wan->ipaddr = 'pppoe';
$wan->ipaddrv6 = 'dhcp6';
$wan->{'dhcp6-ia-pd-len'} = '8';
$wan->{'dhcp6-ia-pd-send-hint'} = '1';
if (!isset($xml->ppps)) {
    $xml->addChild('ppps');
}
$session = $xml->ppps->addChild('ppp');
$session->ptpid = '0';
$session->type = 'pppoe';
$session->if = 'pppoe0';
$session->ports = 'vtnet0';
$session->mtu = '1492';
// The simulated access concentrator does not require authentication.
$session->username = 'lab';
$session->password = base64_encode(bin2hex(random_bytes(16)));
