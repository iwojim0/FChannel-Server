#!/bin/sh
if ! docker inspect fchan-builder >/dev/null 2>&1; then
  echo "builder missing"
  exit 3
fi

docker exec fchan-builder sh -c 'cd /src && go build ./... 2>&1; echo BUILD_EXIT=$?; go test ./activitypub/ -count=1 2>&1; echo TEST_EXIT=$?'
