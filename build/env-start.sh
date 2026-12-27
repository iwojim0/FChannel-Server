#!/bin/sh
# Create (or recreate) a persistent Go builder container and install the
# toolchain + module cache in detached mode; returns quickly.
docker rm -f fchan-builder >/dev/null 2>&1 || true
docker ps -q --filter ancestor=alpine:latest --filter status=running | xargs -r docker kill >/dev/null 2>&1 || true

docker run -d --name fchan-builder \
  -v /workspace/FChannel-Server:/src \
  -v fchan-gopath:/go \
  -w /src \
  -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false \
  alpine:latest sh -c 'apk add --no-cache git go >/tmp/apk.log 2>&1 && go mod download >/tmp/mod.log 2>&1 && touch /tmp/ready; sleep infinity'

echo "builder started"
docker ps --filter name=fchan-builder --format '{{.Names}} {{.Status}}'
