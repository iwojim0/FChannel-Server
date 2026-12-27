#!/bin/sh
docker exec fchan-builder sh -c 'cd /src && go vet ./activitypub/... ./route/... ./post/... ./util/... 2>&1; go test -count=1 ./activitypub/ ./post/... ./route/... ./util/ 2>&1 | tail -20'
