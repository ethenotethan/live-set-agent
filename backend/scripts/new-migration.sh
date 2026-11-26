#!/bin/sh
# Start a new migration: scripts/new-migration.sh add_track_ratings
# Creates the next numbered pair of files, ready to fill in.
set -eu
name="${1:?usage: scripts/new-migration.sh lower_case_name}"
case "$name" in *[!a-z0-9_]*) echo "use lower case letters, digits and underscores" >&2; exit 1 ;; esac
dir="$(dirname "$0")/../internal/db/migrations"
last="$(ls "$dir" | sed -n 's/^\([0-9]\{6\}\)_.*/\1/p' | sort | tail -1)"
next="$(printf '%06d' $(( 1${last:-000000} - 1000000 + 1 )))" # the leading 1 stops the zeros being read as octal
for direction in up down; do
  file="$dir/${next}_${name}.${direction}.sql"
  printf -- "-- %s\nbegin;\nset local lock_timeout = '5s';\n\n\n\ncommit;\n" "Describe what this $direction migration does." > "$file"
  echo "created $file"
done
