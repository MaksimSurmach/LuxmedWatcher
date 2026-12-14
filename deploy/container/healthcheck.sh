#!/bin/sh
exec wget -q -T 5 -t 1 -O /dev/null http://127.0.0.1:8080/healthz
