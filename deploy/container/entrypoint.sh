#!/bin/sh
set -eu
if [ "$(id -u)" = 0 ]; then
  echo 'refusing to run the watcher as root' >&2
  exit 78
fi
umask 077
exec "$@"
