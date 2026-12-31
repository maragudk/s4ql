#!/bin/sh
# A package's complete round advances it alone. A partial round or a finding
# leaves the bases of every package in place.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
mkdir -p internal/sql/mutation merged
printf 'a=first\nb=second\n' > internal/sql/mutation/round.txt
cat > gh <<'GH'
#!/bin/sh
case "$*" in
*artifacts*) printf 'new 3\nold 2\nside 1\n' ;;
'run download '*)
  mkdir -p "$7"
  case "$3" in
  3) echo a ;;
  2) echo all ;;
  *) exit 1 ;;
  esac >"$7/round" ;;
*jobs*) ;;
*) exit 1 ;;
esac
GH
cat > git <<'GIT'
#!/bin/sh
case "$*" in
'merge-base --is-ancestor side HEAD'|'merge-base --is-ancestor new old'|'merge-base --is-ancestor second old') exit 1 ;;
'merge-base --is-ancestor '*) ;;
*) exit 1 ;;
esac
GIT
chmod +x gh git
export PATH="$tmp:$PATH" RUNNER_TEMP="$tmp" GH_REPO=test GH_TOKEN=test
base=$(sh "$here/mutation-bases.sh")
[ "$base" = 'a=new,b=second' ] || { echo "unexpected bases $base"; exit 1; }

export SHA=next SINCE=round BASE="$base" PKGS=a RUN= SAMPLE=1 SEED=1 SKIP= LISTED=true
export MUTANTS=2 SHARDS=1 SHARD_RESULT=success MERGE_OUTCOME=success RUN_ID=1 RUN_URL=run CHANGED_TESTS=false
touch merged/summary.md
printf 'mutants=2\npending=0\nunexplained=0\nstale=0\nuncovered=0\n' >merged/counts
check() {
 got=$(sh "$here/mutation-report.sh" report)
 [ "$got" = "issue=$1
complete=$2" ] || { echo "unexpected report $got"; exit 1; }
}
check false true
SAMPLE=2 check false false
RUN=filter check false false
SKIP=filter check false false
LISTED=false check false false
printf 'mutants=2\npending=0\nunexplained=0\nstale=0\nuncovered=1\n' >merged/counts
check true false
