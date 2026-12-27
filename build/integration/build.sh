#!/bin/sh
docker exec fchan-builder sh -c 'cd /src && go build -o fchan-test . 2>&1 && echo FCHAN_OK && go build -o build/integration/seed-bin ./build/integration/seed 2>&1 && echo SEED_OK && go build -o build/integration/driver-bin ./build/integration/driver 2>&1 && echo DRIVER_OK && go build -o build/integration/mitrafake-bin ./build/integration/mitrafake 2>&1 && echo MITRAFAKE_OK'
