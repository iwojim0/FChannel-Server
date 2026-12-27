#!/bin/sh
docker exec fchan-builder sh -c 'cd /src && go test -count=1 ./activitypub/ 2>&1 | tail -3'
