#!/bin/sh
docker exec fchan-builder sh /src/build/integration/onebox-start.sh 2>&1 | tail -3
