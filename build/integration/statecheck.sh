#!/bin/sh
docker exec fchan-builder sh -c '
echo "== follower =="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,follower from follower"
echo "== peer =="
psql -h localhost -p 5433 -U postgres -d fchan -c "select instance,software from peer"
echo "== deliver/undo lines =="
grep -hE "APDEBUG (deliver|peer-detect)|undo follow" /tmp/fchan-a.log | tail -8'
