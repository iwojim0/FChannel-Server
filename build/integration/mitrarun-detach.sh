#!/bin/sh
# usage: mitrarun-detach.sh [503]   (accepts "503" or "MR503=1")
case "$1" in
503) mr=1 ;;
MR503=1) mr=1 ;;
*) mr=0 ;;
esac
docker exec -d -e MR503="$mr" -e STRICT_GET_SIGNATURE=1 fchan-builder sh -c 'sh /src/build/integration/mitraflow.sh > /tmp/mitrarun.out 2>&1'
