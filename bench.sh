#!/bin/bash
# Benchmark script for context caching

set -e

if [ "$(cpupower frequency-info -o proc | tail -n +2 | fgrep -v performance)" != "" ]; then
    echo "Error: CPU frequency scaling is not set to performance mode."
    echo "Set it to performance mode for more consistent results:"
    echo "  sudo cpupower frequency-set -g performance"
    exit 1
fi

# Also warn if the clock isn't pinned. The "performance" governor still allows
# turbo boost up to the max frequency, which causes variance from thermal
# throttling and from per-core boost residency. Pinning min == max == base
# frequency removes both sources.
MIN_FREQ=$(cat /sys/devices/system/cpu/cpu0/cpufreq/scaling_min_freq 2>/dev/null || true)
MAX_FREQ=$(cat /sys/devices/system/cpu/cpu0/cpufreq/scaling_max_freq 2>/dev/null || true)
if [ -n "$MIN_FREQ" ] && [ -n "$MAX_FREQ" ] && [ "$MIN_FREQ" != "$MAX_FREQ" ]; then
    echo "Warning: CPU frequency is not pinned (min=${MIN_FREQ}kHz, max=${MAX_FREQ}kHz)."
    echo "For lower variance, pin both bounds to the CPU's base frequency:"
    BASE_FREQ=$(cat /sys/devices/system/cpu/cpu0/cpufreq/base_frequency 2>/dev/null || true)
    if [ -n "$BASE_FREQ" ]; then
        echo "  sudo cpupower frequency-set -d ${BASE_FREQ} -u ${BASE_FREQ}"
    else
        echo "  sudo cpupower frequency-set -d <base_freq_kHz> -u <base_freq_kHz>"
    fi
fi

# spinlooks [procs] [looks] [rounds]: the calibration of PSGSPINLOOKS, the
# number of times the queue's Load looks before it yields (internal/nbcq). It
# runs the unlimited-skim cells of the Dispatch benchmark for each number of
# looks, in a different order in each round, and compares each number with the
# largest one for each processor count.
if [ "$1" = spinlooks ]; then
    PROCS=${2:-"1 2 8 $(nproc)"}
    LOOKS=${3:-"1 2 4 8 16 32 64 256"}
    ROUNDS=${4:-4}
    PREFIX="bench_spinlooks_$(date -u +%Y%m%dT%H%M%SZ)"
    BIN="$PWD/$PREFIX.test"
    (cd bench && go test -c -o "$BIN" .)
    trap 'rm -f "$BIN"' EXIT
    set -- $LOOKS
    for round in $(seq 1 "$ROUNDS"); do
        for procs in $PROCS; do
            for looks in "$@"; do
                echo "round $round, $procs processors, $looks looks"
                PSGSPINLOOKS=$looks "$BIN" -test.run='^$' -test.cpu="$procs" -test.benchtime=1x -test.timeout=2h \
                    -test.bench='^BenchmarkDispatch$/^workload=/^body=/^regime=/^P=/^D=/^sut=streampool-unlimited-skim$' \
                    >>"${PREFIX}_p${procs}_n${looks}.txt" 2>&1
            done
        done
        set -- "${@:2}" "$1" # the next round starts with the next number
    done
    for procs in $PROCS; do
        FILES=$(for looks in $(printf '%s\n' $LOOKS | sort -rn); do echo "${PREFIX}_p${procs}_n${looks}.txt"; done)
        REPORT_FILE="${PREFIX}_p${procs}_report.txt"
        benchstat -filter '.unit:(tasks/sec OR p99-dispatch-us)' $FILES >"$REPORT_FILE"
        echo "Report for $procs processors saved to: $REPORT_FILE"
        grep -E '^ +│|^geomean' "$REPORT_FILE" || true
    done
    exit 0
fi

if [ $# -gt 0 ]; then
    TAG="$1"; shift
fi
BENCH_FILE="bench_${TAG:+${TAG}_}$(date -u +%Y%m%dT%H%M%SZ).txt"
>"$BENCH_FILE"
tail -f "$BENCH_FILE" &
tailpid=$!
trap "kill $tailpid" EXIT

if [ $# -eq 0 ]; then
    set -- -bench='^BenchmarkCombinerThroughput$' -count=6 -timeout=10h
fi

echo "Running benchmarks ${TAG:+($TAG)}..."
go test -run='^$' "$@" >>"$BENCH_FILE" 2>&1
echo "Benchmarks completed. Results saved to: $BENCH_FILE"

# Normalize the results
NORMALIZED_FILE="${BENCH_FILE%.*}_norm.txt"
echo "Normalizing results..."
internal/bin/benchnorm < "$BENCH_FILE" > "$NORMALIZED_FILE"
echo "Normalized results saved to: $NORMALIZED_FILE"

# Generate benchcmp report if baseline exists
if [ -f "bench_norm.txt" ]; then
    STATS_FILE="${BENCH_FILE%.*}_stats.txt"
    echo "Generating stats..."
    benchstat -filter '.name:CombinerThroughput .unit:(p50-combine-latency-ns OR p99-combine-latency-ns OR tasks/sec)' -table '/workload,/duration,/flushPeriod' bench_norm.txt "$NORMALIZED_FILE" > "$STATS_FILE"
    echo "Stats saved to: $STATS_FILE"

    REPORT_FILE="${BENCH_FILE%.*}_report.txt"
    echo "Generating comparison report..."
    internal/bin/benchcmp bench_norm.txt "$NORMALIZED_FILE" > "$REPORT_FILE"
    echo "Comparison report saved to: $REPORT_FILE"
    echo ""
    cat "$REPORT_FILE"
else
    echo "No baseline found (bench_norm.txt). To enable future comparison reports:"
    echo "  cp $NORMALIZED_FILE bench_norm.txt"
fi
