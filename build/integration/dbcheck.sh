#!/bin/sh
docker exec fchan-builder psql -h localhost -p 5433 -U postgres -d fchan -c "select id,name from actor order by id"
