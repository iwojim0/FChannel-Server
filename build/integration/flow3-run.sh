#!/bin/sh
# Bring up onebox fresh, then run the board-reader reply flow.
docker exec fchan-builder sh /src/build/integration/onebox-start.sh 2>&1 | tail -2
docker exec fchan-builder sh /src/build/integration/flow3.sh 2>&1
