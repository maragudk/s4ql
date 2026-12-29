#!/bin/sh
# Runs the command profile of this module in a Linux container, for the target bench-profile of the
# Makefile: see the section "Profiles" of README.md.
#
# The source is mounted for reading alone, and only the results leave the container. The databases, the
# cache, and the temporary files are on a volume of Docker, on the disk of its virtual machine: a
# directory of macOS in the container is many times slower. The program is built with optimisation, as
# the project builds it, and with frame pointers in C, which the profiler walks.
set -eu
cd "$(dirname "$0")/.."

out=${PROFILEOUT:?the directory for the results}
cores=${PROFILECORES:-0-3}
memory=${PROFILEMEMORY:-4g}
mkdir -p "$out"
out=$(cd "$out" && pwd)

commit=$(git rev-parse HEAD)
[ -z "$(git status --porcelain -- . ':!bench/results')" ] || commit=changed
if [ "$(uname)" = Darwin ]; then
	load=$(sysctl -n vm.loadavg | awk '{ print $2 }')
	machine="Docker on macOS $(sw_vers -productVersion), $(sysctl -n machdep.cpu.brand_string)"
else
	load=$(cut -d ' ' -f 1 /proc/loadavg)
	machine="Docker on $(uname -sr)"
fi

docker run --rm --cpuset-cpus "$cores" --memory "$memory" \
	-v "$PWD":/src:ro -v "$out":/out -v /work \
	-v s4ql-gomod:/go/pkg/mod -v s4ql-gocache:/root/.cache/go-build \
	-e TMPDIR=/work -e SQLITE_TMPDIR=/work \
	-e CGO_CFLAGS="-O2 -g -fno-omit-frame-pointer -mno-omit-leaf-frame-pointer" \
	-w /src/bench "golang:$(sed -n 's/^go //p' go.mod)" sh -euc '
		go build -buildvcs=false -o /usr/local/bin/profile ./cmd/profile
		limits="$3, cores $1, memory $2, databases on $(df -T /work | awk "NR == 2 { print \$2 }")"
		shift 3
		profile run -dir /work -out /out -container "$limits" "$@"
	' sh "$cores" "$memory" "$machine" -commit "$commit" -machine-load "$load" "$@"
