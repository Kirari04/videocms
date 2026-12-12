#!/bin/sh
set -eu

# Docker copies the image directory owners into fresh named volumes. Older
# volumes and host bind mounts retain their original ownership. Never change
# ownership or modes on a mount. Honor explicit non-root users.
if [ "$(id -u)" = 0 ]; then
    for path in database videos logs "$FolderVideoUploadsPriv" "$FolderVideoQualitysPriv" "$StorageScratchDir" database/database.sqlite database/database.sqlite-wal database/database.sqlite-shm; do
        if [ -e "$path" ] && [ "$(stat -c %u "$path")" != 10001 ]; then
            exec /app/videocms "$@"
        fi
    done
    exec su-exec videocms /app/videocms "$@"
fi
exec /app/videocms "$@"
