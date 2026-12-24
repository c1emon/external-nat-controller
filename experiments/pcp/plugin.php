<?php
// In-memory configuration for the disposable lab only.
if (PHP_SAPI !== 'cli' || !is_file('/mnt/lab.pf') ||
    !str_contains((string)shell_exec('/sbin/ifconfig vtnet0'), 'ether 52:54:00:00:77:00')) {
    exit(1);
}
require_once("config.inc");
require_once("util.inc");
require_once("interfaces.inc");
require_once("plugins.inc");
require_once("/usr/local/etc/inc/plugins.inc.d/miniupnpd.inc");
$config['installedpackages']['miniupnpd']['config'][0] = [
    "enable" => "1", "ext_iface" => "wan", "iface_array" => "lan",
    "allow_third_party_mapping" => "pcp", "enable_natpmp" => "1",
    "enable_upnp" => "0", "permdefault" => "1",
    "permuser1" => "allow 8443-8445 198.51.100.10/32 443",
    "permuser2" => "allow 8443-8445 198.51.100.11/32 443"
];
miniupnpd_configure_do(true);
