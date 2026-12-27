#!/bin/sh
# Verify the standard-peer Create bypass actually logged (followers page empty).
docker exec fchan-builder sh -c "grep -c 'caching without follower check' /tmp/fchan-a.log; grep 'APDEBUG create: standard peer' /tmp/fchan-a.log | tail -2"
