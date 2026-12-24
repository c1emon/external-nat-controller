#!/bin/bash
# Source only inside the disconnected Debian VM, after topology.sh.
set -eo pipefail
umask 077
test "$PWD" = /root/lab
test "$(ls /sys/class/net)" = lo
test -z "$(ip -n box route show default)"
test -z "$(ip -n box -6 route show default)"
test -d /run/extnat
test -e /run/netns/wan
# shellcheck source=/dev/null
source ./api.sh
export v4=198.51.100.10
export v6=fd12:3456::10
# Fresh sockets only. 'none' does not by itself prove rule removal.
probe() {
  local host=$1 port=$2 proto=${3:-tcp} src=${4:-} endpoint out
  if [[ $host == *:* ]]; then
    endpoint="[$host]:$port"
    : "${src:=2001:db8:2::2}"
  else
    endpoint="$host:$port"
    : "${src:=203.0.113.2}"
  fi
  if out=$(flow "$proto" "$endpoint" 0 "$src" 2>&1); then
    printf '%s %s %s -> %s\n' "$src" "$proto" "$endpoint" "${out##* }"
  else
    printf '%s %s %s -> none (%s)\n' "$src" "$proto" "$endpoint" "${out:0:96}"
  fi
}
matrix() {
  local h p t
  for h in "$@"; do
    for p in 8443 9443; do
      for t in tcp udp; do probe "$h" "$p" "$t" & done
    done
  done
  wait
}
# Control the nested guest through its lab serial port, not the management API.
serial_send() {
  test -S serial
  {
    printf '%s' "$1" | fold -b -w 80 | while IFS= read -r s || [[ -n $s ]]; do
      printf %s "$s"
      sleep .06
    done
    printf '\r'
    sleep 0.25
  } | socat -u - UNIX-CONNECT:serial
}
millis() { date +%s%3N; }
