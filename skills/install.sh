#!/usr/bin/env sh
# Link the operator skill into the skills folder of a coding agent, so it can run Akmatori through the akm CLI.
#   skills/install.sh            # Claude Code (~/.claude/skills/akmatori)
#   skills/install.sh codex      # Codex (~/.codex/skills/akmatori)
#   skills/install.sh <dir>      # any folder that holds skills
set -e
here=$(cd "$(dirname "$0")" && pwd)
case "${1:-claude}" in
  claude) target="$HOME/.claude/skills" ;;
  codex)  target="$HOME/.codex/skills" ;;
  *)      target="$1" ;;
esac
mkdir -p "$target"
ln -sfn "$here/akmatori" "$target/akmatori"
echo "linked $target/akmatori -> $here/akmatori"
