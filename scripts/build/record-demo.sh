#!/usr/bin/env bash
# Records assets/demo/reconc-demo.gif from a real run of `reconc demo`.
# Usage: scripts/build/record-demo.sh
# Needs vhs 2.0.1, ttyd 1.7.7, ffmpeg, and the JetBrains Mono Nerd Font.
# None of them is needed to build or test Reconc.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
for tool in go vhs ttyd ffmpeg; do
  command -v "$tool" >/dev/null || { printf 'record-demo: %s is missing\n' "$tool" >&2; exit 1; }
done
work="$(mktemp -d "${TMPDIR:-/tmp}/reconc-record.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT

(cd "$root" && go build -trimpath -o "$work/bin/reconc" ./cmd/reconc)
(cd "$work" && PATH="$work/bin:$PATH" vhs "$root/assets/demo/reconc-demo.tape")

# The finished picture also opens the loop for one frame, so that a viewer
# without animation sees the whole story instead of an empty terminal.
last="$(ffprobe -v error -count_frames -show_entries stream=nb_read_frames -of csv=p=0 "$work/reconc-demo.gif")"
ffmpeg -v error -i "$work/reconc-demo.gif" -filter_complex "
  [0]split=2[end][all];
  [end]trim=start_frame=$((last - 1)),setpts=PTS-STARTPTS[end];
  [end][all]concat=n=2,split=2[colors][frames];
  [colors]palettegen=max_colors=64:stats_mode=full[palette];
  [frames][palette]paletteuse=dither=none:diff_mode=rectangle" -r 25 "$work/loop.gif"

# The still is the block: the picture of the demo that stands longest before
# the end.
ffmpeg -v error -i "$work/reconc-demo.gif" -an -f framemd5 "$work/frames.txt"
still="$(awk -F ', *' '!/^#/ { if ($6 == last) length_++; else { length_ = 1; last = $6 } seen[NR] = length_; frame[NR] = $2; hash[NR] = $6 }
  END { for (i in seen) if (hash[i] != last && seen[i] > best) { best = seen[i]; at = frame[i] } print at }' "$work/frames.txt")"
ffmpeg -v error -i "$work/reconc-demo.gif" -vf "select=eq(n\,$still)" -frames:v 1 "$work/still.png"

mkdir -p "$root/assets/demo"
cp "$work/loop.gif" "$root/assets/demo/reconc-demo.gif"
cp "$work/still.png" "$root/assets/demo/reconc-demo-blocked.png"
ls -l "$root/assets/demo"
