#!/bin/sh
# State dump for the onebox federation test (run on the DinD host):
#   docker exec ... wrapper included, just run this script on the host.
docker exec fchan-builder sh -c '
echo "=== B follower ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,follower from follower"
echo "=== A following ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,following from following"
echo "=== A follower ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,follower from follower"
echo "=== B cache ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,type,actor from cacheactivitystream"
echo "=== deliver/errs ==="
grep -h "APDEBUG deliver" /tmp/fchan-a.log | tail -10
grep -hE "APDEBUG (verify fail|rejecting|ignoring|cannot finger)" /tmp/fchan-a.log /tmp/fchan-b.log | tail -8
echo "=== servers ==="
wget -q -O /dev/null http://127.0.0.1:3010/nodeinfo/2.0.json && echo A_UP || echo A_DOWN
wget -q -O /dev/null http://127.0.0.1:3020/nodeinfo/2.0.json && echo B_UP || echo B_DOWN'
