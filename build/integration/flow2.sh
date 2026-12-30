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

# C changes its profile; delivery to D must be an actor Update and B must
# refresh the cached remote actor profile.
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd actorupdate -me board-c -summary "updated board-c summary"
sleep 10
echo "=== B actor update processing ==="
if grep -q 'actor update received for http://localhost:3010/board-c' /tmp/fchan-b.log; then
  echo "ACTOR_UPDATE_OK"
else
  echo "ACTOR_UPDATE_MISSING"
  exit 1
fi

# C posts; delivery to D must go as standard Announce (object IRI)
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd post -me board-c > /tmp/fchan-post.out 2>&1
sleep 12

POST_IRI=$(grep -o 'posted: http[^ ]*' /tmp/fchan-post.out | tail -1 | awk '{print $2}')
echo "POST_IRI $POST_IRI"

echo "=== B cacheactivitystream (expect the announced A-side note) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c "select id,type,actor from cacheactivitystream"

# Group audience: drop the relay-cached repost, then rebroadcast the note with
# an audience that only names the group's followers collection. The board must
# cache it because it follows the group (FEP-1b12 membership), not because it is
# named as a recipient. Then Undo(Announce) must withdraw it again.
echo "=== group audience rebroadcast + announce undo (board-d follows board-c) ==="
psql -h localhost -p 5434 -U postgres -d fchan -c \
  "delete from cacheactivitystream where id='$POST_IRI'; delete from replies where id='$POST_IRI'"

cd /tmp/fchan-b && ./build/integration/driver-bin -cmd grouprepost -me board-d -target "$POST_IRI" -to http://localhost:3010/board-c
GROUPREPOST_RC=$?
psql -h localhost -p 5434 -U postgres -d fchan -tAc \
  "select count(*) from cacheactivitystream where id='$POST_IRI' and actor='http://localhost:3020/board-d'" | sed 's/^/GROUP_AUDIENCE_CACHE /'

cd /tmp/fchan-b && ./build/integration/driver-bin -cmd undorepost -me board-d -target "$POST_IRI" -to http://localhost:3010/board-c
UNDOREPOST_RC=$?
psql -h localhost -p 5434 -U postgres -d fchan -tAc \
  "select count(*) from cacheactivitystream where id='$POST_IRI' and actor='http://localhost:3020/board-d'" | sed 's/^/AFTER_UNDO_CACHE /'

echo "GROUPREPOST_RC $GROUPREPOST_RC UNDOREPOST_RC $UNDOREPOST_RC"

echo "=== deliver lines ==="
grep -h 'APDEBUG deliver' /tmp/fchan-a.log | tail -8
grep -hE 'APDEBUG (verify fail|rejecting|ignoring|cannot finger|follow for unknown)' /tmp/fchan-a.log /tmp/fchan-b.log | tail -8
