#!/bin/sh
docker exec fchan-builder sh -c '
echo "=== B follower (expect board-d <- board-c) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,follower from follower order by id"
echo "=== A following (expect board-c -> board-d) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,following from following order by id"
echo "=== A follower (expect board-c <- board-d) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,follower from follower order by id"
echo "=== B cacheactivitystream (expect announced A note) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,type,actor from cacheactivitystream"
echo "=== B orphan cache rows (id empty) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select count(*) as orphans from cacheactivitystream where id is null or length(id)=0"
echo "=== verify/reject lines (expect none) ==="
grep -hE "APDEBUG (verify fail|rejecting|ignoring|cannot finger|follow for unknown)" /tmp/fchan-a.log /tmp/fchan-b.log | tail -8
echo "=== deliver lines A ==="
grep -h "APDEBUG deliver" /tmp/fchan-a.log | tail -4'
