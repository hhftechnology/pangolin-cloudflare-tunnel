#!/usr/bin/env bash
# Prints how long each recorded video under a folder runs, and the total,
# so a CI run shows how much video evidence it kept.
#   scripts/evidence-length.sh <folder>
set -euo pipefail
dir=${1:?usage: evidence-length.sh <folder>}
if ! command -v ffprobe >/dev/null; then
  if [[ -n "${CI:-}" ]] && command -v apt-get >/dev/null; then
    sudo apt-get install -y -qq ffmpeg >/dev/null
  else
    echo "ffprobe is not installed, so the video length cannot be measured."
    exit 0
  fi
fi
total=0
lines=()
while IFS= read -r -d '' f; do
  s=$(ffprobe -v error -show_entries format=duration -of csv=p=0 "$f" 2>/dev/null || true)
  # Playwright's WebM files may not record a duration; count the frames then.
  if [[ -z "$s" || "$s" == "N/A" ]]; then
    s=$(ffprobe -v error -count_packets -select_streams v:0 \
      -show_entries stream=nb_read_packets,r_frame_rate -of csv=p=0 "$f" |
      awk -F, '{ split($1, r, "/"); printf "%.1f", $2 / (r[1] / r[2]) }')
  fi
  total=$(awk -v t="$total" -v s="$s" 'BEGIN { printf "%.1f", t + s }')
  lines+=("$(printf '%7.1fs  %s' "$s" "${f#"$dir"/}")")
done < <(find "$dir" -name '*.webm' -print0 | sort -z)
printf '%s\n' "${lines[@]}"
summary=$(awk -v t="$total" 'BEGIN { printf "%d videos, %d min %02d s in total", 0, t / 60, t % 60 }')
summary="${#lines[@]}${summary#0}"
echo "$summary"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    echo "### Recorded evidence: $summary"
    echo '```'
    printf '%s\n' "${lines[@]}"
    echo '```'
  } >>"$GITHUB_STEP_SUMMARY"
fi
