#!/bin/sh
# Installed in the drill container as hs-reembed: replaces memory_units.embedding of the family copy with the
# hsfakellm embedding of each text, so that recalls with hsfakellm query embeddings find memories.
set -eu
pg="env PGPASSWORD=hindsight /home/openclaw/.pg0/installation/18.7.0/bin/psql -X -q -At -h 127.0.0.1 -p 5432 -U hindsight -d hindsight"
$pg -c "SELECT id || E'\t' || json_build_object('model', 'openai/text-embedding-3-small', 'input', text)::text FROM memory_units WHERE embedding IS NOT NULL" |
while IFS="$(printf '\t')" read -r id body; do
	vec=$(curl -sf -X POST -H 'Content-Type: application/json' -d "$body" http://127.0.0.1:18080/v1/embeddings | jq -c '.data[0].embedding')
	echo "UPDATE memory_units SET embedding = '$vec' WHERE id = '$id';"
done >/tmp/reembed.sql
$pg -v ON_ERROR_STOP=1 -f /tmp/reembed.sql
echo "re-embedded $(grep -c UPDATE /tmp/reembed.sql) memory units"
rm /tmp/reembed.sql
