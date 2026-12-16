#!/bin/sh
# Removes the Knoll root helper with the package (not on an upgrade).
set -e
if [ "$1" = remove ]; then
	/usr/bin/knoll root-helper uninstall || true
fi
exit 0
