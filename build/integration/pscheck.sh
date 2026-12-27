#!/bin/sh
docker exec fchan-builder sh -c 'ps w | grep -v grep | grep mitrafake; wget -q -O- -T 2 http://127.0.0.1:3030/nodeinfo/2.0.json && echo PORT3030_BUSY || echo PORT3030_FREE'
