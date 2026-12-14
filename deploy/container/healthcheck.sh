#!/bin/sh
addr=${HEALTH_ADDR:-:8080}
exec wget -q -T 5 -t 1 -O /dev/null "http://127.0.0.1:${addr##*:}/healthz"
