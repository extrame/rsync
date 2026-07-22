#!/bin/bash
# Build rsync C library for CGO

set -e

RSYNC_ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
GOSYNC_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BUILD_DIR="$GOSYNC_ROOT/cgo/build"
RSYNC_LIB="$BUILD_DIR/librsync.a"

mkdir -p "$BUILD_DIR"

echo "Building rsync library..."
echo "RSYNC_ROOT: $RSYNC_ROOT"
echo "BUILD_DIR: $BUILD_DIR"

cd "$RSYNC_ROOT"

# Check if configure exists
if [ ! -f configure ]; then
    echo "Running autoreconf..."
    autoreconf -i 2>/dev/null || true
fi

# Configure rsync (minimal config for library)
if [ ! -f config.h ]; then
    echo "Configuring rsync..."
    ./configure --disable-shared --enable-static --without-included-popt 2>&1 | tail -20
fi

# Build rsync object files
echo "Compiling rsync object files..."
make rsync 2>&1 | tail -30

# Copy the static library
if [ -f rsync ]; then
    echo "rsync binary built successfully"
else
    echo "ERROR: Failed to build rsync"
    exit 1
fi

echo "Build complete: $RSYNC_ROOT/rsync"
