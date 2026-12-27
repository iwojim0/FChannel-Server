#!/bin/sh
# Legacy federation flow inside onebox: board-a (A) follows board-b (B),
# B auto-accepts, then B posts and A should cache the note.
# Run inside the builder container:
#   docker exec fchan-builder sh /src/build/integration/flow1.sh
set -x

cd /tmp/fchan-a && ./build/integration/driver-bin -cmd follow -me board-a -target http://localhost:3020/board-b
sleep 12

echo "=== B: follower table (expect board-b <- board-a) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id, follower, activityid from follower"

echo "=== A: following table ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id, following from following"

echo "=== A: peer table (expect localhost:3020 fchan) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select instance, software from peer"

cd /tmp/fchan-b && ./build/integration/driver-bin -cmd post -me board-b
sleep 12

echo "=== A: cacheactivitystream (expect the posted note) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id, type, actor from cacheactivitystream"

echo "=== A inbox log tail ==="
tail -12 /tmp/fchan-a.log
echo "=== B inbox log tail ==="
tail -12 /tmp/fchan-b.log
