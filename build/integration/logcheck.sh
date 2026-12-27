#!/bin/sh
docker exec fchan-builder sh -c 'grep -n "APDEBUG inbox /fedi/inbox" -A 3 /tmp/fchan-a.log | tail -20; echo ---; grep -nE "hello from mitrafake|WantToCache|Create processing|GetCollection" /tmp/fchan-a.log | tail'
