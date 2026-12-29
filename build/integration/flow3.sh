#!/bin/sh
# Board-reader reply flow: a real POST to /post (MakeActorPost) answering a
# federated root topic whose object id ends in a hyphenated uuid. Exercises the
# two regressions the client fix addresses: the reply must bind to and group
# under the federated root (not the last local thread), and a reloaded reply
# popup's stale "NaN" target must fall back to the quote instead of a 400.
#
# A board only answers a form post once its captcha passes, so the flow runs
# against a captcha-enabled board (seeded below). Requires onebox started (see
# flow3-run.sh).
# Run inside the builder container:
#   docker exec fchan-builder sh /src/build/integration/flow3.sh
set -x
set -e

cd /tmp/fchan-a && ./build/integration/seed-bin -board replyb -captcha
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd replyform -me replyb
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd nestedreply -me board-a
cd /tmp/fchan-a && ./build/integration/driver-bin -cmd mention -me board-a

echo "=== A: replies grouped under the federated root ==="
psql -h localhost -p 5433 -U postgres -d fchan -c \
  "select inreplyto, count(*) from replies where inreplyto like '%objects/01a2b848%' group by inreplyto"

echo "=== A: off-board mention kept as mention ==="
psql -h localhost -p 5433 -U postgres -d fchan -c \
  "select id, actor, attributedto, inreplyto from cacheactivitystream join replies using(id) where id like '%/mention-%' order by id desc limit 1"

echo "=== A: recent driver and board activity ==="
grep -hE 'MENTION_OK|NESTEDREPLY_OK|REPLYFORM_OK|NAN_GUARD_OK|is not a valid thread|Incorrect captcha|APDEBUG quote|FAIL' /tmp/fchan-a.log | grep -v 'convert command is deprecated' | tail -20 || true

if grep -q 'FAIL' /tmp/fchan-a.log; then
  exit 1
fi
