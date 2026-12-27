#!/usr/bin/env bash
# Runs the MySQL driver tests (./internal/agent/drivers/mysql/) as four
# go test processes at once, split by the first letter of the test name
# (four, so that each stays inside the timeout also with -race).
# Every argument is passed to each go test (for example
# -race -short -timeout 120m); -run and -list are refused (the shards
# choose the tests).
#
# Before the shards start, the script checks that every top-level test of
# the package matches exactly one shard pattern. Each shard writes its
# output to its own log in DBPANEL_DRIVER_LOG_DIR (default: a new
# directory under ${TMPDIR:-/tmp}). The script waits for all shards, also
# when one fails early, and its exit code is non-zero when the check or
# any shard fails. A shard's time is from the start to its log's last
# write.
#
# For testing this script only: DBPANEL_DRIVER_SHARDS replaces the shard
# patterns (separated by spaces; the completeness check uses them too),
# and DBPANEL_DRIVER_SAMPLE gives, one per shard, the -run pattern each
# shard process is started with instead of its own (the check still uses
# the shard patterns), so a short sample can stand in for a whole run.
# A warning line says when either is set.
set -euo pipefail

# A -run or -list of the caller would replace every shard's own -run, or
# list instead of testing, and the gate would still end green: refused.
for arg in "$@"; do
	case $arg in
	-run | -run=* | --run | --run=* | -test.run | -test.run=* | --test.run | --test.run=* | \
		-list | -list=* | --list | --list=* | -test.list | -test.list=* | --test.list | --test.list=*)
		echo "FAIL: $arg is not allowed: the shards choose the tests; run go test -run for a few tests" >&2
		exit 2
		;;
	esac
done
for var in DBPANEL_DRIVER_SHARDS DBPANEL_DRIVER_SAMPLE; do
	if [[ -n ${!var:-} ]]; then
		echo "WARNING: $var is set (${!var}): this is not the whole driver gate" >&2
	fi
done

pkg=./internal/agent/drivers/mysql/
default_shards='^Test[A-F] ^Test[G-L] ^Test[M-Q] ^Test[^A-Q]'
read -r -a shards <<<"${DBPANEL_DRIVER_SHARDS:-$default_shards}"
runs=("${shards[@]}")
if [[ -n ${DBPANEL_DRIVER_SAMPLE:-} ]]; then
	read -r -a runs <<<"$DBPANEL_DRIVER_SAMPLE"
	if ((${#runs[@]} != ${#shards[@]})); then
		echo "FAIL: DBPANEL_DRIVER_SAMPLE has ${#runs[@]} patterns, want ${#shards[@]}" >&2
		exit 1
	fi
fi

cd "$(dirname "$0")/.."

log_dir=${DBPANEL_DRIVER_LOG_DIR:-}
if [[ -z $log_dir ]]; then
	log_dir=$(mktemp -d "${TMPDIR:-/tmp}/dbpanel-driver-test.XXXXXX")
else
	mkdir -p "$log_dir"
fi
echo "driver test logs: $log_dir"

# Completeness: every top-level test in exactly one shard, and no
# example, fuzz or benchmark function that no shard would run.
list=$log_dir/list.txt
if ! go test "$pkg" -list '.*' >"$list" 2>&1; then
	echo "FAIL: cannot list the driver tests:" >&2
	cat "$list" >&2
	exit 1
fi
bad=0
names=0
while IFS= read -r name; do
	case $name in
	Test*)
		names=$((names + 1))
		hits=0
		for p in "${shards[@]}"; do
			if LC_ALL=C grep -Eq -- "$p" <<<"$name"; then
				hits=$((hits + 1))
			fi
		done
		if ((hits != 1)); then
			echo "FAIL: $name matches $hits shard patterns, want 1" >&2
			bad=1
		fi
		;;
	Example* | Fuzz* | Benchmark*)
		echo "FAIL: $name is not run by any shard" >&2
		bad=1
		;;
	esac
done <"$list"
if ((names == 0)); then
	echo "FAIL: no tests listed in $pkg" >&2
	bad=1
fi
if ((bad)); then
	exit 1
fi
echo "completeness: $names tests, each in exactly one of ${#shards[@]} shards"

# Each shard runs in its own process group (setsid), so an interruption
# reaches the go test process and the test binary it started, and nothing
# else.
pids=()
stop() {
	trap - INT TERM
	local pid
	for pid in "${pids[@]}"; do
		kill -INT -- "-$pid" 2>/dev/null || true
	done
	wait 2>/dev/null || true
	exit 130
}
trap stop INT TERM

start=$(date +%s)
for i in "${!shards[@]}"; do
	setsid -w go test "$pkg" -run "${runs[$i]}" "$@" >"$log_dir/shard$((i + 1)).log" 2>&1 &
	pids+=("$!")
	echo "shard $((i + 1)) (-run ${runs[$i]}): pid $! started"
done

# Wait for every shard, also after one has failed.
failed=0
codes=()
for i in "${!pids[@]}"; do
	code=0
	wait "${pids[$i]}" || code=$?
	codes+=("$code")
	if ((code != 0)); then
		failed=1
	fi
done
trap - INT TERM

for i in "${!shards[@]}"; do
	n=$((i + 1))
	log=$log_dir/shard$n.log
	secs=$(($(stat -c %Y "$log") - start))
	echo "shard $n (-run ${runs[$i]}): exit ${codes[$i]}, ${secs}s, log $log"
	if ((codes[i] != 0)); then
		grep -E -- '--- FAIL' "$log" || true
		echo "--- last lines of shard $n:"
		tail -n 40 "$log"
	fi
done
exit "$failed"
