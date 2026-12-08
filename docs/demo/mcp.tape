# The GIF of the README: Claude Code moves a task through karukan's MCP
# tools, is refused for an unfinished dependency, and fixes its plan.
#
# It needs:
# - karukan on 127.0.0.1:8080, as in the README's quick start;
# - the board of seed.mts, with the project's id in KARUKAN_PROJECT:
#   KARUKAN_PROJECT=$(node docs/demo/seed.mts). Seed again before each
#   recording, because a recording changes the board;
# - Claude Code as claude on the PATH, logged in, with CLAUDE_CONFIG_DIR
#   set and the folder /demo trusted.
#
# To record it with the official image of VHS, v0.12.1, from the root of
# the repository, with the terminal on the host's network:
#
#   docker run --rm --network host -e KARUKAN_PROJECT \
#     -e CLAUDE_CONFIG_DIR=/claude -v "$CLAUDE_CONFIG_DIR:/claude" \
#     -v "<claude's binary>:/usr/local/bin/claude:ro" -v "$PWD:/vhs" \
#     ghcr.io/charmbracelet/vhs:v0.12.1@sha256:ea49a6a1c529be83153e88321892b5585964418f0b9055e8c1e0d732194234a3 \
#     docs/demo/mcp.tape
#
# karukan has no read that lists projects, so the session gets the
# project's id in its system prompt. It has karukan's tools only, without
# Claude Code's own; --verbose shows each call and its answer, the refusal
# too; the tips are off.
#
# VHS was killed while it made a GIF of a recording this long, with 3 GB of
# memory, so the tape records an MP4, and ffmpeg makes the GIF from it,
# two passes for the palette. The GIF keeps the rows below Claude
# Code's header, which names the account's plan, and ends a few seconds
# after the turn, at 42 seconds for this recording:
#
#   ffmpeg -t 42 -i docs/demo/mcp.mp4 \
#     -vf 'fps=10,crop=1280:812:0:128,palettegen=stats_mode=diff' palette.png
#   ffmpeg -t 42 -i docs/demo/mcp.mp4 -i palette.png -lavfi \
#     'fps=10,crop=1280:812:0:128[x];[x][1:v]paletteuse=dither=none:diff_mode=rectangle' \
#     docs/demo/mcp.gif

Output docs/demo/mcp.mp4

Set Shell bash
Set FontSize 16
Set Width 1280
Set Height 940
Set Padding 20
Set Framerate 10
Set TypingSpeed 40ms

Env DISABLE_AUTOUPDATER "1"

Hide
Type@5ms "export PS1='$ ' && mkdir -p /demo && cd /demo && clear"
Enter
Sleep 1s
Type@5ms `claude --mcp-config '{"mcpServers":{"karukan":{"type":"http","url":"http://127.0.0.1:8080/mcp"}}}' --strict-mcp-config --allowedTools 'mcp__karukan__*' --tools '' --verbose --settings '{"spinnerTipsEnabled":false}' --append-system-prompt "The karukan project's id is $KARUKAN_PROJECT."`
Enter
Sleep 12s
Show

Sleep 1s
Type "Move the Release 1.4 task to Done in karukan. It shipped with all of its work. If karukan refuses, read why and fix it."
Sleep 1s
Enter
Sleep 150s
