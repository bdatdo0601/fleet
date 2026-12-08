#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
CHARM_DIR=$(CDPATH='' cd -- "$SCRIPT_DIR/.." && pwd)
NEBULANET_DIR=$(CDPATH='' cd -- "$CHARM_DIR/../nebulanet" && pwd)

mkdir -p "$CHARM_DIR/app/libs"
cd "$NEBULANET_DIR"
gomobile bind -target=android/arm,android/arm64 -androidapi 30 -o "$CHARM_DIR/app/libs/nebulanet.aar" .
