#!/bin/bash
# Disposable offline Debian VM only, after the isolated topology is up.
set -eo pipefail
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -d /run/extnat
test -e /run/netns/client
# shellcheck source=/dev/null
source ./api.sh
testflows() {
  local label proto addr src
  for proto in tcp udp; do
    for label in "$@"; do
      (case $label in
        4) addr=203.0.113.1:8443; src=203.0.113.2;;
        4x) addr=203.0.113.1:8443; src=203.0.113.3;;
        6) addr='[2001:db8:2::1]:8443'; src=2001:db8:2::2;;
        6x) addr='[2001:db8:2::1]:8443'; src=2001:db8:2::3;;
        direct) addr='[2001:db8:4::10]:443'; src=2001:db8:2::2;;
        44) addr=203.0.113.1:8444; src=203.0.113.2;;
        *) exit 1;;
      esac
      res=$(flow "$proto" "$addr" 0 "$src" 2>&1) || :
      printf '%s %s %s\n' "$label" "$proto" "${res:0:85}") &
    done
  done
  wait
}
