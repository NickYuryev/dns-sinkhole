#!/bin/sh
# Laptop mode: this Mac uses the sinkhole as its DNS resolver, on any network.
#
#   sudo scripts/laptop.sh install    once: install the daemon (idle until "on")
#        scripts/laptop.sh on         point macOS DNS at it (no password)
#        scripts/laptop.sh off        restore your previous DNS (no password)
#        scripts/laptop.sh status     on or off, is it blocking, query counts
#        scripts/laptop.sh allow example.com   never block it, subdomains too
#   sudo scripts/laptop.sh uninstall  turn off and remove everything
#
# The daemon runs as root because macOS only lets root listen on port 53
# (AdGuard Home installs the same way). It listens on 127.0.0.1 only, and does
# nothing unless macOS DNS points at it, so "on" and "off" just flip DNS.
set -eu

LABEL=dev.nickyuryev.dns-sinkhole
BIN=/usr/local/bin/dns-sinkhole
STATE=${SINKHOLE_STATE:-"/Library/Application Support/dns-sinkhole"} # overridden only in tests
USERDIR="$STATE/user" # owned by you: the allowlist and your saved DNS settings
PLIST=/Library/LaunchDaemons/$LABEL.plist
LOG=/Library/Logs/dns-sinkhole.log
BACKUP="$USERDIR/dns-backup.tsv"
METRICS=127.0.0.1:9153

need_root() { [ "$(id -u)" = 0 ] || { echo "run with sudo: sudo $0 $1" >&2; exit 1; }; }

services() { networksetup -listallnetworkservices | tail -n +2 | grep -v '^\*'; }

# macOS keeps old answers until their TTL runs out; flushing needs root, so it's best effort.
flush() { dscacheutil -flushcache 2>/dev/null || true; killall -HUP mDNSResponder 2>/dev/null || true; }

# The last answer line, or nothing: dig prints its errors on stdout, starting with ";".
answers() { dig @127.0.0.1 +short +time=1 +tries=1 "$1" A 2>/dev/null | grep -v '^;' | tail -1; }

is_on() { [ -f "$BACKUP" ]; }

install_() {
	need_root install
	here=$(cd "$(dirname "$0")/.." && pwd)
	[ -x "$here/bin/sinkhole" ] || { echo "build first: make build" >&2; exit 1; }
	owner=${SUDO_USER:?run with sudo from your own account}
	mkdir -p /usr/local/bin "$USERDIR"
	install -m 755 "$here/bin/sinkhole" "$BIN"
	touch "$USERDIR/allowlist.txt" "$USERDIR/blocklist.txt"
	chown -R "$owner" "$USERDIR"
	cat >"$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>Label</key><string>$LABEL</string>
	<key>ProgramArguments</key><array>
		<string>$BIN</string>
		<string>--listen=127.0.0.1:53</string>
		<string>--metrics-listen=$METRICS</string>
		<string>--list-cache=$STATE/blocklist.cache</string>
		<string>--allowlist=$USERDIR/allowlist.txt</string>
		<string>--custom-blocklist=$USERDIR/blocklist.txt</string>
	</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardErrorPath</key><string>$LOG</string>
</dict></plist>
EOF
	launchctl bootout system/$LABEL 2>/dev/null || true
	launchctl bootstrap system "$PLIST"
	for _ in $(seq 1 60); do
		if [ -n "$(answers example.com)" ]; then
			echo "installed. Turn it on with: $0 on"
			return 0
		fi
		sleep 1
	done
	echo "installed, but it did not answer within 60s; see $LOG" >&2
	exit 1
}

uninstall() {
	need_root uninstall
	if is_on; then off; fi
	launchctl bootout system/$LABEL 2>/dev/null || true
	rm -rf "$PLIST" "$BIN" "$STATE"
	echo "uninstalled. The log stays at $LOG."
}

on() {
	if is_on; then echo "already on."; return 0; fi
	# Never point DNS at something that isn't answering: that would cut off the internet.
	[ -n "$(answers example.com)" ] || { echo "the sinkhole isn't answering; run: sudo $0 install" >&2; exit 1; }
	services | while IFS= read -r s; do
		printf '%s\t%s\n' "$s" "$(networksetup -getdnsservers "$s" | grep -v "aren't any" | tr '\n' ' ')"
	done >"$BACKUP.tmp"
	mv "$BACKUP.tmp" "$BACKUP"
	services | while IFS= read -r s; do
		networksetup -setdnsservers "$s" 127.0.0.1 2>/dev/null || echo "skipped: $s"
	done
	flush
	echo "on."
}

off() {
	if ! is_on; then echo "already off."; return 0; fi
	while IFS="$(printf '\t')" read -r s servers; do
		# shellcheck disable=SC2086  # servers is a space-separated list
		networksetup -setdnsservers "$s" ${servers:-empty} 2>/dev/null || echo "skipped: $s"
	done <"$BACKUP"
	rm "$BACKUP"
	flush
	echo "off."
}

status() {
	if is_on; then echo "mode:    on"; else echo "mode:    off"; fi
	if launchctl print system/$LABEL >/dev/null 2>&1; then echo "daemon:  installed"; else echo "daemon:  not installed"; fi
	echo "system:  $(scutil --dns | awk '/nameserver\[0\]/ {print $3; exit}')"
	echo "test:    example.com -> $(answers example.com || true)   stats.g.doubleclick.net -> $(answers stats.g.doubleclick.net || true)"
	curl -s "http://$METRICS/metrics" |
		sed -n 's/^sinkhole_query_duration_seconds_count{.*status="\([a-z_]*\)"} \([0-9]*\)$/\1 \2/p' |
		awk '{ n[$1] += $2 } END { for (s in n) { printf "%s%s %d", sep, s, n[s]; sep = ", " } if (sep) print "" }' |
		sed 's/^/queries: /'
}

allow() {
	[ $# = 1 ] || { echo "usage: $0 allow example.com" >&2; exit 1; }
	echo "$1" >>"$USERDIR/allowlist.txt"
	flush
	echo "allowed $1 and its subdomains (takes effect within a few seconds)."
}

cmd=${1:-status}
[ $# -gt 0 ] && shift
case $cmd in
install) install_ ;;
uninstall | on | off | status | allow) $cmd "$@" ;;
*) echo "usage: $0 install|on|off|status|allow <domain>|uninstall" >&2; exit 1 ;;
esac
