#!/bin/sh
# Standard-format federation flow inside onebox: exercises Follow (object IRI),
# Accept confirmation (HandleFollowConfirmation), the reverse legacy follow,
# and the FEP-1b12 Announce rebroadcast with remote fetch.
# Requires onebox started with APSTD_PEER=localhost:3020 so A treats B as a
# standard-format peer (see flow2-run.sh).
# Run inside the builder container:
#   docker exec fchan-builder sh /src/build/integration/flow2.sh
set -x

cd /tmp/fchan-a && ./build/integration/seed-bin -board board-c 2>&1 | tail -1
cd /tmp/fchan-b && ./build/integration/seed-bin -board board-d 2>&1 | tail -1

# A (standard sender) follows D on B
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd follow -me board-c -target http://localhost:3020/board-d
sleep 10

echo "=== B follower (expect board-d <- board-c) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,follower from follower"
echo "=== A following (expect board-c -> board-d via HandleFollowConfirmation) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,following from following"

# B follows C back (legacy sender path into standard-aware A)
cd /tmp/fchan-b && ./build/integration/driver-bin -cmd follow -me board-d -target http://localhost:3010/board-c
sleep 10
echo "=== A follower (expect board-c <- board-d) ==="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,follower from follower"

# C posts; delivery to D must go as standard Announce (object IRI)
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd post -me board-c
sleep 12

echo "=== B cacheactivitystream (expect the announced A-side note) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,type,actor from cacheactivitystream"
echo "=== deliver lines ==="
grep -h 'APDEBUG deliver' /tmp/fchan-a.log | tail -8
grep -hE 'APDEBUG (verify fail|rejecting|ignoring|cannot finger|follow for unknown)' /tmp/fchan-a.log /tmp/fchan-b.log | tail -8
