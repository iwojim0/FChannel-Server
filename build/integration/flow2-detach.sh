#!/bin/sh
docker exec -d fchan-builder sh -c 'sh /src/build/integration/flow2.sh > /tmp/flow2.out 2>&1'
