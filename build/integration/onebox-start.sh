#!/bin/sh
# One-box FChannel<->FChannel federation test: two server instances + two
# postgres databases inside one container. Idempotent: full fresh restart.
# Run inside the builder container, e.g.:
#   docker exec fchan-builder sh /src/build/integration/onebox-start.sh
set -e

log() { echo "[onebox] $*"; }

if ! command -v initdb >/dev/null 2>&1; then
  apk add --no-cache postgresql16 postgresql16-contrib >/tmp/apk-pg.log 2>&1
fi

# The server paints its captchas with ImageMagick on startup, and the board only
# answers a form post when the captcha check passes, so the UI posting path
# (POST /post -> POST <actor>/outbox) can not be exercised without it.
if ! command -v convert >/dev/null 2>&1; then
  apk add --no-cache imagemagick font-freefont >/tmp/apk-im.log 2>&1
fi

if ! pg_isready -h localhost -p 5433 >/dev/null 2>&1; then
  if [ ! -d /tmp/pg-a/PG_VERSION ]; then
    su -s /bin/sh postgres -c "initdb -D /tmp/pg-a --auth=trust" >/tmp/initdb-a.log 2>&1
    su -s /bin/sh postgres -c "initdb -D /tmp/pg-b --auth=trust" >/tmp/initdb-b.log 2>&1
  fi
  su -s /bin/sh postgres -c "pg_ctl -D /tmp/pg-a -o '-p 5433 -k /tmp -c listen_addresses=localhost' -l /tmp/pg-a.log start" >/dev/null 2>&1 || true
  su -s /bin/sh postgres -c "pg_ctl -D /tmp/pg-b -o '-p 5434 -k /tmp -c listen_addresses=localhost' -l /tmp/pg-b.log start" >/dev/null 2>&1 || true
  sleep 3
fi

pkill -f fchan-test || true
sleep 1

dropdb -h localhost -p 5433 -U postgres fchan 2>/dev/null || true
dropdb -h localhost -p 5434 -U postgres fchan 2>/dev/null || true
createdb -h localhost -p 5433 -U postgres fchan
createdb -h localhost -p 5434 -U postgres fchan

setup_instance() {
  name=$1; port=$2; dbport=$3; apstd=$4
  rm -rf /tmp/$name
  mkdir -p /tmp/$name
  (cd /src && tar cf - --exclude=.git .) | (cd /tmp/$name && tar xf -)
  psql -q -h localhost -p $dbport -U postgres -d fchan -f /tmp/$name/databaseschema.psql >/tmp/schema-$name.log 2>&1
  cat > /tmp/$name/config/config-init <<EOF
instance:localhost:$port
instancetp:http://
instancename:main
instanceport:$port
instancesalt:test-salt
cookiekey:test-cookie
dbhost:localhost
dbport:$dbport
dbuser:postgres
dbpass:test
dbname:fchan
apstandardformat:$apstd
apdebug:true
apallowprivate:true
EOF
  mkdir -p /tmp/$name/pem/board /tmp/$name/media
}

setup_instance fchan-a 3010 5433 true
setup_instance fchan-b 3020 5434 false

# optional: pre-seed A's peer detection as 'standard' for the given instance
# (APSTD_PEER=localhost:3020) instead of restarting a server mid-test
if [ -n "$APSTD_PEER" ]; then
  psql -q -h localhost -p 5433 -U postgres -d fchan -c "insert into peer(instance,software,checked) values('$APSTD_PEER','standard',NOW()) on conflict (instance) do update set software='standard', checked=NOW()"
fi

(cd /tmp/fchan-a && setsid env APDEBUG=1 AP_ALLOW_PRIVATE=true ./fchan-test > /tmp/fchan-a.log 2>&1 < /dev/null &)
(cd /tmp/fchan-b && setsid env APDEBUG=1 AP_ALLOW_PRIVATE=true ./fchan-test > /tmp/fchan-b.log 2>&1 < /dev/null &)

i=0
until wget -q -O /dev/null http://127.0.0.1:3010/nodeinfo/2.0.json && wget -q -O /dev/null http://127.0.0.1:3020/nodeinfo/2.0.json; do
  i=$((i+1))
  [ $i -gt 30 ] && { log "servers did not come up"; tail -5 /tmp/fchan-a.log /tmp/fchan-b.log; exit 1; }
  sleep 2
done

(cd /tmp/fchan-a && env AP_ALLOW_PRIVATE=true ./build/integration/seed-bin -board board-a) 2>&1 | tail -1
(cd /tmp/fchan-b && env AP_ALLOW_PRIVATE=true ./build/integration/seed-bin -board board-b) 2>&1 | tail -1

wget -q -O- "http://127.0.0.1:3010/.well-known/webfinger?resource=acct:board-a@localhost:3010" | head -c 200
echo

wget -q -O- http://127.0.0.1:3010/nodeinfo/2.0.json | grep -q '"name":"fchan"' || { log "nodeinfo software name missing"; tail -5 /tmp/fchan-a.log; exit 1; }
wget -q -O- http://127.0.0.1:3010/.well-known/federation | grep -q 'FEP-67ff' || { log "FEDERATION.md not served"; tail -5 /tmp/fchan-a.log; exit 1; }

log "onebox ready"
