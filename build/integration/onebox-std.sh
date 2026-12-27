#!/bin/sh
docker exec -e APSTD_PEER=localhost:3020 fchan-builder sh /src/build/integration/onebox-start.sh 2>&1 | tail -2
