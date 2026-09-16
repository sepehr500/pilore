#!/usr/bin/env sh
# Assemble assets/demo.gif from the frames written by TestDemoFrames.
# Requires: freeze (charmbracelet), ffmpeg, python3 + Pillow.
set -eu
frames=${1:-/tmp/pilore-demo-frames}
out=${2:-assets/demo.gif}
font=${PILORE_DEMO_FONT:-"JetBrainsMono Nerd Font"}

cd "$(dirname "$0")/.."
i=0
while read -r name ms; do
  png="$frames/${name%.ans}.png"
  [ -f "$png" ] || freeze --language ansi "$frames/$name" -o "$png" \
    --font.family "$font" --font.size 13 --background "#1e1e1e" \
    --padding 18 --window=false --border.radius 0 --line-height 1.2 >/dev/null </dev/null
  i=$((i+1))
done < "$frames/frames.txt"

# ffmpeg concat demuxer honours per-frame durations; downscale once, then
# two-pass palette for a clean gif.
python3 - "$frames" <<'PY'
import sys, os
d = sys.argv[1]
with open(os.path.join(d, "concat.txt"), "w") as f:
    lines = [l.split() for l in open(os.path.join(d, "frames.txt")) if l.strip()]
    for name, ms in lines:
        f.write(f"file '{os.path.join(d, name[:-4])}.png'\nduration {int(ms)/1000:.3f}\n")
    # concat needs the last file repeated so its duration is honoured
    f.write(f"file '{os.path.join(d, lines[-1][0][:-4])}.png'\n")
PY
ffmpeg -y -loglevel error -f concat -safe 0 -i "$frames/concat.txt" \
  -vf "scale=1400:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=96:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle" \
  -loop 0 "$out"
ls -la "$out" | awk '{printf "%s %.1f MB\n", $9, $5/1048576}'
