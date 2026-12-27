#!/bin/sh
# usage: mitrarun.sh [503]
docker exec -e MR503="$1" fchan-builder sh /src/build/integration/mitraflow.sh
