#!/bin/sh
# On the inner guest. Only display the lab subset of active PF rules.
set -eu
php /root/proof.php
pfctl -sn | grep -E 'proof[BC]|20443' || :
pfctl -sr | grep -E 'proof[BC]|admfilter' || :
pfctl -a proofC -sn
pfctl -a proofC -sr
