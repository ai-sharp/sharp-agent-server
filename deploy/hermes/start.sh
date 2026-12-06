#!/bin/sh
set -eu
/opt/hermes/.venv/bin/python /opt/sharp/configure.py
exec /opt/hermes/.venv/bin/python -c '
import os, sys
os.setgroups([10000])
os.setgid(10000)
os.setuid(10000)
os.environ["HOME"] = "/opt/data"
os.execv("/opt/hermes/.venv/bin/hermes", ["hermes", *sys.argv[1:], "--no-supervise"])
' "$@"
