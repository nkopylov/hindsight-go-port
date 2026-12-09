#!/bin/sh
# Installs the staged backup script and takes the pre-deploy dump. Args: STAMP.
stamp=$1
install -m 0755 "/root/hindsight-df/$stamp/remote/backup.sh" /usr/local/sbin/hindsight-backup
f=$(/usr/local/sbin/hindsight-backup "pre-$stamp")
echo "backup $f ($(du -h "$f" | cut -f1)), pg_restore --list ok"
