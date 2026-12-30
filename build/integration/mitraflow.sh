#!/bin/sh
# Container-side Mitra emulation flow. Run inside fchan-builder (onebox
# running). MR503=1 makes the fake's webfinger answer
# "HTTP/1.1 503 Forwarding failure" (user's live topology) so only the
# AP-native direct actor fetch can make the follow succeed.
# The fake strictly verifies the Accept it receives (Mitra-style signature
# rules, GMT date only) and afterwards sends a standard Undo; the board must
# drop the follower row.
#
# Outbound coverage: while the fake still follows the board, we post on the
# board via driver-bin (real Create->AddFollowersTo->MakeRequestInbox path).
# The fake asserts the delivered Create is #Public on the object AND that
# GET of the post's object IRI returns a document whose top-level id matches
# (the apx fetch check Mitra runs on inbound threads).
pkill -f mitrafake-bin 2>/dev/null; sleep 1
cd /tmp/fchan-a && env AP_ALLOW_PRIVATE=true ./build/integration/seed-bin -board fedi -captcha 2>&1 | tail -1

# A board only answers a form post after the captcha check passes. Seed the
# requirement in again so a rerun of this script (board already present) gets it
# too: the form path below is posted like a reader posts it.
psql -h localhost -p 5433 -U postgres -d fchan -c \
  "insert into actorauth (type, board) select 'captcha','fedi' where not exists (select 1 from actorauth where board='fedi' and type='captcha')" >/dev/null

cd /tmp/fchan-a && WEBFINGER_503="$MR503" ./build/integration/mitrafake-bin http://localhost:3010/fedi > /tmp/mitrafake.out 2>&1 &
FAKE_PID=$!

# Trigger the board post once the fake's Follow has been accepted (the
# follower row exists), so delivery reaches the fake's inbox.
echo "== board post for outbound delivery (on Accept) =="
i=0
until psql -h localhost -p 5433 -U postgres -d fchan -tAc \
  "select 1 from follower where id='http://localhost:3010/fedi' limit 1" | grep -q 1; do
  i=$((i+1))
  if [ "$i" -gt 40 ]; then echo "TIMEOUT waiting for Accept follower row"; break; fi
  sleep 1
done

cd /tmp/fchan-a && ./build/integration/driver-bin -cmd post -me fedi -attach http://localhost:3010/public/federation-media.jpg > /tmp/driver.out 2>&1

# Once the fake has answered our thread, answer *its* note back. Dereferencing
# the remote object IRI (a bare Note) used to panic the instance, and the
# answer has to be addressed to the peer actor, not to the note IRI.
echo "== answer the federated note (quote a remote object IRI) =="
i=0
until grep -q 'REPLY_ID http' /tmp/mitrafake.out 2>/dev/null; do
  i=$((i+1))
  if [ "$i" -gt 30 ]; then echo "TIMEOUT waiting for the fake's reply"; break; fi
  sleep 1
done

REMOTE_NOTE=$(grep -o 'REPLY_ID http[^ ]*' /tmp/mitrafake.out | head -1 | cut -d' ' -f2)

if [ -n "$REMOTE_NOTE" ]; then
  cd /tmp/fchan-a && ./build/integration/driver-bin -cmd quote -me fedi -target "$REMOTE_NOTE" > /tmp/quote.out 2>&1
else
  echo "QUOTE SKIP: no federated note to answer"
fi

echo "REMOTE_NOTE $REMOTE_NOTE"
grep -h "QUOTE_OK\|AUTHOR\|answered:" /tmp/quote.out 2>/dev/null

# Now the same answer through the path a reader takes: a form POST to the actor
# outbox with the note in inReplyTo and quoted in the comment (POST /post
# forwards here). It has to be delivered to the note author as well; the
# handler used to webfinger the note IRI, get a 404 and answer 500 without
# writing or delivering anything.
if [ -n "$REMOTE_NOTE" ]; then
  cd /tmp/fchan-a && ./build/integration/driver-bin -cmd form -me fedi -target "$REMOTE_NOTE" > /tmp/form.out 2>&1
  echo "FORM_RC $?"
else
  echo "FORM SKIP: no federated note to answer"
fi

grep -h "FORM_POST_OK\|FAIL" /tmp/form.out 2>/dev/null

wait $FAKE_PID
FAKE_RC=$?
cat /tmp/mitrafake.out

echo "== reply-in-thread with Mitra-length object/media ids =="
# mitrafake answers REPLY_ID <iri>; the reply Create carries a >100 char
# object id, an attachment whose IRI is "url" and inReplyTo = the board post.
REPLY_ID=$(grep -o 'REPLY_ID http[^ ]*' /tmp/mitrafake.out | head -1 | cut -d' ' -f2)
POST_IRI=$(grep -o 'posted: http[^ ]*' /tmp/driver.out | head -1 | cut -d' ' -f2)
POST_URL=$(echo "$POST_IRI" | sed 's#//localhost:#//127.0.0.1:#')
echo "REPLY_ID $REPLY_ID (length ${#REPLY_ID})"
echo "POST_IRI $POST_IRI"

REPLIES_ROW=0
CACHE_ROW=0
ATTACH_ROW=0
ATTACH_REF=0
ID_LEN=0
THREAD_HIT=0

if [ -n "$REPLY_ID" ] && [ -n "$POST_IRI" ]; then
  REPLIES_ROW=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select count(*) from replies where id='$REPLY_ID' and inreplyto='$POST_IRI'")
  CACHE_ROW=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select count(*) from cacheactivitystream where id='$REPLY_ID'")
  ATTACH_ROW=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select count(*) from cacheactivitystream where id like 'http://127.0.0.1:3030/media/%' and coalesce(href,'') <> '' and mediatype='image/jpeg'")
  ATTACH_REF=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select count(*) from cacheactivitystream where id='$REPLY_ID' and coalesce(attachment,'') <> ''")
  ID_LEN=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select character_maximum_length from information_schema.columns where table_name='replies' and column_name='id'")
  THREAD_HIT=$(wget -q -O- --header "Accept: application/activity+json" "$POST_URL" 2>/dev/null | grep -c "$REPLY_ID")
fi

echo "REPLIES_ROW $REPLIES_ROW CACHE_ROW $CACHE_ROW ATTACH_ROW $ATTACH_ROW ATTACH_REF $ATTACH_REF REPLIES_ID_LEN $ID_LEN THREAD_HIT $THREAD_HIT"

echo "== inbound HTML becomes board text =="
HTML_LEAK=0
QUOTE_HIT=0
PLAIN_HIT=0
CONTENT=""

if [ -n "$REPLY_ID" ]; then
  CONTENT=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
    "select content from cacheactivitystream where id='$REPLY_ID'")

  case "$CONTENT" in
    *"<p>"*|*"class="*|*"<em>"*) HTML_LEAK=1 ;;
  esac

  case "$CONTENT" in
    *">>$POST_IRI"*) QUOTE_HIT=1 ;;
  esac

  case "$CONTENT" in
    *"reply in thread from mitrafake"*) PLAIN_HIT=1 ;;
  esac
fi

echo "HTML_LEAK $HTML_LEAK QUOTE_HIT $QUOTE_HIT PLAIN_HIT $PLAIN_HIT"
echo "CONTENT <<$CONTENT>>"

echo "== the board form answers a federated note =="
FORM_POST=$(grep -c "FORM_POST_OK" /tmp/form.out 2>/dev/null)
FORM_SEND=$(grep -c "FORM_REPLY_OK" /tmp/mitrafake.out 2>/dev/null)
FORM_HANDLER_FAIL=$(grep -c "ObjectFromForm" /tmp/fchan-a.log 2>/dev/null)

[ -n "$FORM_POST" ] || FORM_POST=0
[ -n "$FORM_SEND" ] || FORM_SEND=0
[ -n "$FORM_HANDLER_FAIL" ] || FORM_HANDLER_FAIL=0

echo "FORM_POST $FORM_POST FORM_SEND $FORM_SEND FORM_HANDLER_FAIL $FORM_HANDLER_FAIL"

echo "== board catalog selects the federated note (display fix) =="
# Assert the catalog query's cache branch (actor=$1) returns the note even
# though it is stored in cacheactivitystream rather than activitystream.
FEDI_HELLO=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
  "select count(*) from cacheactivitystream where actor='http://localhost:3010/fedi' and id in (select id from replies where inreplyto='') and type='Note' and content like 'hello from mitrafake%'")
echo "FEDI_HELLO $FEDI_HELLO"

echo "== a standard-peer Note carrying its own actor is still attributed to the board =="
# Pleroma/litepub put the poster IRI in the Note's "actor"; the cached row must
# be keyed to the receiving board, or the feed (which keys on the board IRI)
# drops it and the post is invisible even though it was accepted.
PLEROMA_ACTOR_NOTE=$(psql -h localhost -p 5433 -U postgres -d fchan -tAc \
  "select count(*) from cacheactivitystream where actor='http://localhost:3010/fedi' and id in (select id from replies where inreplyto='') and type='Note' and content like 'pleroma actor note from mitrafake%'")
echo "PLEROMA_ACTOR_NOTE $PLEROMA_ACTOR_NOTE"

echo "== A follower table (expect no row for the alice actor after Undo) =="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,follower,activityid from follower"
echo "== A cacheactivitystream (expect the mitrafake note cached from the Create) =="
psql -h localhost -p 5433 -U postgres -d fchan -c "select id,type,actor from cacheactivitystream"
echo "== A Create processing errors (expect none) =="
grep -h "Create processing\|Create relay" /tmp/fchan-a.log | tail -4
echo "== A peer table =="
psql -h localhost -p 5433 -U postgres -d fchan -c "select instance,software from peer order by instance"
echo "== A debug verify/reject lines =="
grep -hE "APDEBUG (verify fail|rejecting|ignoring|cannot finger|follow for unknown)" /tmp/fchan-a.log | tail -6
echo "== A deliver/peer-detect/undo lines =="
grep -hE "APDEBUG (deliver|peer-detect)|undo follow" /tmp/fchan-a.log | tail -8

echo "== result =="
RC=$FAKE_RC
if [ "$FEDI_HELLO" -lt 1 ]; then
  echo "DISPLAY FAIL: federated note not shown on /fedi"
  RC=1
fi
if [ "$PLEROMA_ACTOR_NOTE" -lt 1 ]; then
  echo "DISPLAY FAIL: standard-peer note carrying its own actor not shown on /fedi"
  RC=1
fi
if [ "$ID_LEN" != "2000" ]; then
  echo "SCHEMA FAIL: replies.id is varchar($ID_LEN), expected 2000"
  RC=1
fi
if [ "$REPLIES_ROW" -lt 1 ]; then
  echo "REPLY FAIL: reply-in-thread was not stored (Mitra-length id dropped)"
  RC=1
fi
if [ "$CACHE_ROW" -lt 1 ]; then
  echo "REPLY FAIL: reply was not written to cacheactivitystream"
  RC=1
fi
if [ "$ATTACH_ROW" -lt 1 ]; then
  echo "REPLY FAIL: inbound attachment url did not reach cacheactivitystream.href"
  RC=1
fi
if [ "$ATTACH_REF" -lt 1 ]; then
  echo "REPLY FAIL: cached note does not reference its attachment"
  RC=1
fi
if [ "$THREAD_HIT" -lt 1 ]; then
  echo "DISPLAY FAIL: reply not served under the post object IRI"
  RC=1
fi
if [ "$HTML_LEAK" -ne 0 ]; then
  echo "DISPLAY FAIL: peer HTML content stored verbatim"
  RC=1
fi
if [ "$QUOTE_HIT" -lt 1 ]; then
  echo "DISPLAY FAIL: mention of a local post not converted into a >>IRI quote"
  RC=1
fi
if [ "$PLAIN_HIT" -lt 1 ]; then
  echo "DISPLAY FAIL: note text lost while importing"
  RC=1
fi
if [ "$FORM_POST" -lt 1 ]; then
  echo "FORM FAIL: the board form refused to answer a federated note"
  RC=1
fi
if [ "$FORM_HANDLER_FAIL" -ne 0 ]; then
  echo "FORM FAIL: the outbox handler failed while answering (see ObjectFromForm in the server log)"
  RC=1
fi
if [ "$FORM_SEND" -lt 1 ]; then
  echo "FORM FAIL: the form answer never reached the peer as its author"
  RC=1
fi
if [ "$RC" -eq 0 ]; then echo "MITRAFLOW PASS"; else echo "MITRAFLOW FAIL rc=$RC"; fi
exit $RC
