#!/bin/bash
# Universal Till POS — uninstaller (portable Linux build). Run from the
# extracted release folder: ./uninstall-unitill.sh
# It stops a running till, then asks before deleting your shop data (database,
# plugins, backups). It cannot delete the folder it runs from — remove that
# last. NOTE: if you installed the .deb package instead, uninstall with
#   sudo apt remove unitill-pos        (keeps your data)
#   sudo apt remove --purge unitill-pos  (also removes /var/lib/unitill data)
cd "$(dirname "$0")" || exit 1

DATA_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/universal-till"

echo "Universal Till — uninstall"
echo

# 1) Stop a running till so nothing is holding the database open.
# Wait for it to really exit (ut-docs#5049): deleting the data folder under a
# live server leaves it running against a deleted database. Delete nothing
# until it is gone.
if pgrep -u "$(id -u)" -x unitill-pos >/dev/null 2>&1; then
  echo "Stopping the running till…"
fi
pkill -u "$(id -u)" -x unitill-pos 2>/dev/null || true
n=0
while pgrep -u "$(id -u)" -x unitill-pos >/dev/null 2>&1 && [ "$n" -lt 15 ]; do
  sleep 1
  n=$((n + 1))
done
if pgrep -u "$(id -u)" -x unitill-pos >/dev/null 2>&1; then
  pkill -9 -u "$(id -u)" -x unitill-pos 2>/dev/null || true
  n=0
  while pgrep -u "$(id -u)" -x unitill-pos >/dev/null 2>&1 && [ "$n" -lt 5 ]; do
    sleep 1
    n=$((n + 1))
  done
fi
if pgrep -u "$(id -u)" -x unitill-pos >/dev/null 2>&1; then
  echo "The till is still running and could not be stopped."
  echo "Stop the unitill-pos process, then run this uninstaller again."
  echo "Nothing was deleted."
  exit 1
fi

# 2) Shop data is precious (sales history, receipts) — never delete it silently.
if [ -d "$DATA_DIR" ]; then
  echo "Your shop data is stored at:"
  echo "  $DATA_DIR"
  echo "This holds your database, installed plugins, and backups."
  echo
  printf "Delete ALL shop data too? This cannot be undone. [y/N] "
  read -r reply
  case "$reply" in
    [yY]|[yY][eE][sS])
      rm -rf "$DATA_DIR"
      echo "Shop data deleted."
      ;;
    *)
      echo "Kept your shop data at $DATA_DIR"
      echo "(A future install will pick it up again.)"
      ;;
  esac
else
  echo "No shop data found at $DATA_DIR — nothing to delete."
fi

# 3) The kiosk setup (unitill-kiosk-setup.sh) may have added two scoped sudo
# grants for the till's service user. Remove them when this runs as root;
# otherwise say how (this uninstaller normally runs as the shop's user).
for grant in /etc/sudoers.d/unitill-kiosk /etc/sudoers.d/unitill-power; do
  if [ -e "$grant" ]; then
    if [ "$(id -u)" = 0 ]; then
      rm -f "$grant" && echo "Removed $grant"
    else
      echo "Also remove the till's sudo grant: sudo rm -f $grant"
    fi
  fi
done

echo
echo "Almost done. To finish removing the app, delete this folder:"
echo "  $(pwd)"
echo
echo "Done."
