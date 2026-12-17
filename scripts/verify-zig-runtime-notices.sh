#!/bin/sh
# Compare the shipped notices with the Zig distribution installed by
# build/Dockerfile.release after its archive checksum has been verified.
set -eu
zig_root=${1:-$(dirname "$(readlink -f "$(command -v zig)")")}
for component in libcxx libcxxabi libunwind; do
  cmp "tools/licenses/native/$component-LICENSE" "$zig_root/lib/$component/LICENSE.TXT"
done
llvm_version=$(awk -F. 'NF == 3 { printf "%d%02d%02d", $1, $2, $3 }' tools/licenses/native/llvm-version)
[ -n "$llvm_version" ]
grep -Eq "^# *define _LIBCPP_VERSION $llvm_version$" "$zig_root/lib/libcxx/include/__config" || {
  echo "LLVM version differs from tools/licenses/native/llvm-version" >&2
  exit 1
}
