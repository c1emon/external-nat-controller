<?php
// One-time bootstrap for the disposable OPNsense Nano guest. No mapping rules.
if (PHP_SAPI !== 'cli' || !is_file('/mnt/both.hash')) {
    exit(1);
}
foreach ([0,1,2] as $i) {
    if (!str_contains((string)shell_exec("/sbin/ifconfig vtnet$i"), "ether 52:54:00:00:77:0$i")) {
        exit("Unexpected lab NIC\n");
    }
}
require_once 'config.inc';
$cfg = OPNsense\Core\Config::getInstance();
$xml = $cfg->object();
if (isset($xml->interfaces->opt1) || count($xml->system->user) !== 1 || isset($xml->nat->rule)) {
    exit("Fresh lab image required\n");
}
$roles = [
    'nat' => 'page-firewall-nat-portforward-edit',
    'filter' => 'page-filter-api',
    'both' => 'page-firewall-nat-portforward-edit,page-filter-api'
];
$uid = 3200;
foreach ($roles as $name => $priv) {
    $record = trim(file_get_contents("/mnt/$name.hash"));
    if (!preg_match('/^[0-9a-f]{64}\|\$6\$/', $record)) {
        exit("Bad lab record\n");
    }
    $u = $xml->system->addChild('user');
    $u->addAttribute('uuid', sprintf("00000000-1111-4000-8000-%012d", $uid));
    $u->uid = $uid++;
    $u->name = "lab$name";
    $u->scope = 'user';
    $u->disabled = '0';
    $u->priv = $priv;
    $u->apikeys = $record;
}
foreach ([
    'wan' => ['vtnet0','203.0.113.1','2001:db8:2::1'],
    'lan' => ['vtnet1','192.0.2.1','2001:db8:1::1'],
    'opt1'=> ['vtnet2','10.77.3.1','2001:db8:3::1']
] as $label => [$dev,$ip,$v6]) {
    unset($xml->interfaces->$label);
    $nic = $xml->interfaces->addChild($label);
    $nic->if = $dev;
    $nic->enable = '1';
    $nic->descr = strtoupper($label);
    $nic->ipaddr = $ip;
    $nic->subnet = '24';
    $nic->ipaddrv6 = $v6;
    $nic->subnetv6 = '64';
}
$cfg->save('Isolated API lab interfaces and temporary accounts');
echo "Lab configuration saved\n";
