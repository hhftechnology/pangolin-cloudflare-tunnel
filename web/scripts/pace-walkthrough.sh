#!/usr/bin/env bash
# Build a review video from one Playwright walkthrough's ordered step stills.
set -euo pipefail

if (( $# < 2 || $# > 3 )); then
  printf 'Usage: bash %s STEP_DIRECTORY OUTPUT.mp4 [SECONDS_PER_STEP]\n' "$0" >&2
  exit 2
fi

dir=$1
out=$2
seconds=${3:-3}
if [[ ! -d "$dir" || "$out" != *.mp4 || ! "$seconds" =~ ^([1-9]|[1-5][0-9]|60)$ ]]; then
  echo 'Use an existing step directory, an .mp4 output, and 1–60 seconds per step.' >&2
  exit 2
fi

shopt -s nullglob
steps=("$dir"/[0-9][0-9]-*.png)
if (( ${#steps[@]} == 0 )); then
  echo 'No walkthrough step screenshots found.' >&2
  exit 1
fi

stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
for i in "${!steps[@]}"; do
  printf -v name '%04d.png' "$i"
  cp -- "${steps[i]}" "$stage/$name"
done

ffmpeg -n -framerate "1/$seconds" -i "$stage/%04d.png" \
  -vf 'fps=24,scale=trunc(iw/2)*2:trunc(ih/2)*2' \
  -c:v libx264 -pix_fmt yuv420p -movflags +faststart -- "$out"
