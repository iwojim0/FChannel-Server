#!/bin/sh
BASE=${BASE:-http://127.0.0.1:3010}
FAILURES=0

fail() {
	echo "FAIL: $1"
	FAILURES=$((FAILURES + 1))
}

first_status() {
	wget -S -O /dev/null "$1" 2>&1 | awk '/HTTP\/1.1/ {print $2; exit}'
}

first_status_post() {
	wget -S -O /dev/null --post-data "$3" --header "Referer: $2" "$1" 2>&1 | awk '/HTTP\/1.1/ {print $2; exit}'
}

check_status() {
	want=$1
	url=$2
	got=$(first_status "$url")
	if [ "$got" != "$want" ]; then
		fail "$url status=$got want=$want"
	else
		echo "OK status $url $got"
	fi
}

check_post_status() {
	want=$1
	url=$2
	data=$3
	got=$(first_status_post "$url" "$BASE/" "$data")
	if [ "$got" != "$want" ]; then
		fail "$url POST status=$got want=$want"
	else
		echo "OK POST $url $got"
	fi
}

check_content_type() {
	want=$1
	url=$2
	got=$(wget -S -O /dev/null "$url" 2>&1 | grep -m1 "Content-Type:" | tr -d '\r')
	if ! echo "$got" | grep -q "$want"; then
		fail "$url content-type missing '$want' ($got)"
	else
		echo "OK content-type $url $got"
	fi
}

check_contains() {
	desc=$1
	url=$2
	pattern=$3
	body=$(wget -q -O - "$url" 2>/dev/null || true)
	if ! echo "$body" | grep -q "$pattern"; then
		fail "$desc ($url) missing pattern: $pattern"
	else
		echo "OK body $desc $url"
	fi
}

check_ap_accept() {
	url=$1
	out=$(wget -S --header "Accept: application/activity+json" -O /dev/null "$url" 2>&1)
	status=$(echo "$out" | awk '/HTTP\/1.1/ {print $2; exit}')
	if [ "$status" != "200" ]; then
		fail "$url AP status=$status want=200"
	elif ! echo "$out" | grep -q "application/ld+json"; then
		fail "$url AP content-type missing application/ld+json"
	else
		echo "OK AP $url"
	fi
}

# The onebox starts board-a and board-b; the flash board uses a dedicated
# board named "f" because GET /f is intentionally not the catch-all board route.
(cd /tmp/fchan-a && env AP_ALLOW_PRIVATE=true ./build/integration/seed-bin -board f) 2>&1 | tail -1

check_status 200 "$BASE/"
check_status 200 "$BASE/board-a"
check_status 200 "$BASE/board-a?page=2"
check_status 200 "$BASE/board-a/catalog"
check_status 200 "$BASE/board-a/archive"
check_status 200 "$BASE/f"
check_status 200 "$BASE/board-a/mentions"
check_status 200 "$BASE/banned"
check_status 404 "$BASE/no-such-board"
check_status 200 "$BASE/api/media?hash=unknown"
check_status 303 "$BASE/news"

check_status 200 "$BASE/board-a/feed.rss"
check_status 200 "$BASE/board-a/feed.atom"
check_status 200 "$BASE/board-a/feed.json"
check_status 400 "$BASE/board-a/feed.badtype"
check_content_type application/rss "$BASE/board-a/feed.rss"
check_content_type application/atom "$BASE/board-a/feed.atom"
check_content_type application/json "$BASE/board-a/feed.json"

check_status 200 "$BASE/.well-known/webfinger?resource=acct:board-a@localhost:3010"
check_status 400 "$BASE/.well-known/webfinger"
check_content_type application/jrd+json "$BASE/.well-known/webfinger?resource=acct:board-a@localhost:3010"
check_status 200 "$BASE/.well-known/nodeinfo"
check_content_type application/jrd+json "$BASE/.well-known/nodeinfo"
check_status 200 "$BASE/nodeinfo/2.0.json"
check_status 200 "$BASE/nodeinfo/2.1.json"
check_status 400 "$BASE/nodeinfo/9.9.json"
check_contains "nodeinfo software" "$BASE/nodeinfo/2.0.json" '"name":"fchan"'
check_status 200 "$BASE/.well-known/federation"
check_status 200 "$BASE/FEDERATION.md"
check_content_type text/markdown "$BASE/.well-known/federation"

check_ap_accept "$BASE/"
check_ap_accept "$BASE/board-a"

KEY=$(grep -h "Mod key:" /tmp/fchan-a.log | tail -1 | awk '{print $4}')
if [ -z "$KEY" ]; then
	fail "admin mod key not found in /tmp/fchan-a.log"
else
	check_status 200 "$BASE/$KEY/"
	check_contains "admin verify page" "$BASE/$KEY/" "Verify"
	check_status 404 "$BASE/not-the-mod-key/"
fi

check_post_status 302 "$BASE/settheme" "theme=gruvbox"

if [ "$FAILURES" -eq 0 ]; then
	echo "UI_CHECK PASS"
else
	echo "UI_CHECK FAIL ($FAILURES)"
	exit 1
fi
