#!/bin/sh
docker exec fchan-builder sh -c 'grep -hE "APDEBUG create|wantToCache|getcollection|Create processing|Create relay" /tmp/fchan-a.log | tail -12'
