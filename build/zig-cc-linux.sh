#!/bin/sh
# Zig 0.14.0 prints the LLD map to stdout for --print-map. Go captures
# successful external-link output, so preserve it here during release validation.
set -eu
case "${0##*/}" in
  zig-cc-x86_64-linux-musl) target=x86_64-linux-musl; driver=cc ;;
  zig-cxx-x86_64-linux-musl) target=x86_64-linux-musl; driver=c++ ;;
  zig-cc-aarch64-linux-musl) target=aarch64-linux-musl; driver=cc ;;
  zig-cxx-aarch64-linux-musl) target=aarch64-linux-musl; driver=c++ ;;
  *) echo "unknown Linux target: $0" >&2; exit 1 ;;
esac
if [ -n "${LIT_LINK_MAP_DIR:-}" ]; then
  for arg do
    if [ "$arg" = "-Wl,--print-map" ]; then
      exec zig "$driver" -target "$target" "$@" > "$LIT_LINK_MAP_DIR/$target.map"
    fi
  done
fi
exec zig "$driver" -target "$target" "$@"
