#!/bin/sh
# Sets up the Knoll root helper at the first install, and refreshes its binary at each upgrade.
# See docs/security.md, "The root helper".
set -e
[ "$1" = configure ] || exit 0
if [ -e /etc/knoll/root.json ]; then
	/usr/bin/knoll root-helper install --refresh || echo "knoll: the root helper was not refreshed: run knoll root-helper setup" >&2
	exit 0
fi
uid="${SUDO_UID:-${PKEXEC_UID:-}}"
if [ -n "$uid" ] && [ "$uid" != 0 ]; then
	/usr/bin/knoll root-helper install --user "$uid" || echo "knoll: the root helper was not set up: run knoll root-helper setup" >&2
fi
exit 0
