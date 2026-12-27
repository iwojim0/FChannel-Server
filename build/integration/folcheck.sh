#!/bin/sh
docker exec fchan-builder sh -c '
acct=$(grep -oh "actors/alice[0-9]*" /tmp/fchan-a.log | tail -1 | sed "s#actors/##")
wget -q -O- --header "Accept: application/activity+json" --header "User-Agent: FChannel/main" "http://127.0.0.1:3030/actors/$acct/followers"
echo'
