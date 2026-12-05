#!/bin/sh
# The shell make runs the heavy targets' recipes with while DOCK_HEAVY_LOCK
# is set (Makefile): each recipe line waits for the lock and holds it while
# it runs (scripts/check/lock.go). make calls it as `locked.sh -c LINE`.
exec go run ./scripts/check lock /bin/sh "$@"
