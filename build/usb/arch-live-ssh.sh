#!/bin/sh
# Backward-compatible name for the live SSH launcher.
exec sh "$(cd "$(dirname "$0")" && pwd)/live-ssh.sh"
