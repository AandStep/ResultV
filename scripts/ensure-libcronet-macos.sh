#!/usr/bin/env bash
# Creates a universal libcronet.dylib (amd64 + arm64) in build/darwin/ for
# macOS app bundle packaging. Required for sing-box naive on macOS with
# with_purego (see docs/build-naive.md).
#
# Newer cronet-go releases ship libcronet.a (CGO) only in the darwin_* modules;
# upstream does not publish a prebuilt .dylib for Darwin. When .dylib is absent,
# we link one per architecture from libcronet.a using the same flags as
# libcronet_cgo.go in those modules, then merge with lipo.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DEST="$REPO_ROOT/build/darwin/libcronet.dylib"
mkdir -p "$(dirname "$DEST")"

go mod download "github.com/sagernet/cronet-go/lib/darwin_amd64"
go mod download "github.com/sagernet/cronet-go/lib/darwin_arm64"

DIR_AMD64=$(go list -m -json "github.com/sagernet/cronet-go/lib/darwin_amd64" | grep '"Dir"' | head -1 | awk -F'"' '{print $4}')
DIR_ARM64=$(go list -m -json "github.com/sagernet/cronet-go/lib/darwin_arm64" | grep '"Dir"' | head -1 | awk -F'"' '{print $4}')

LIB_AMD64="$DIR_AMD64/libcronet.dylib"
LIB_ARM64="$DIR_ARM64/libcronet.dylib"
STATIC_AMD64="$DIR_AMD64/libcronet.a"
STATIC_ARM64="$DIR_ARM64/libcronet.a"

# Matches github.com/sagernet/cronet-go/lib/darwin_{amd64,arm64}/libcronet_cgo.go.
# Avoid -force_load: Chromium 154+ archives include unused macOS keychain objects
# (unexportable_key_apple.o, user_verifying_key_mac.o) that reference unbundled
# crypto::* symbols. Pulling only the public Cronet C API symbols via -u lets
# ld64 resolve the exact transitive closure used by purego without dead objects.
link_dylib_from_static() {
	local arch="$1"
	local mod_dir="$2"
	local out_dylib="$3"
	local static="$mod_dir/libcronet.a"
	if [ ! -f "$static" ]; then
		echo "ERROR: $static not found" >&2
		exit 1
	fi

	local sym_list="$TMP/exports-$arch.txt"
	nm -gUj "$static" | grep -E '^_(Cronet_|bidirectional_stream_)' | sort -u > "$sym_list" || true
	local sym_count
	sym_count=$(wc -l < "$sym_list" | tr -d ' ')
	if [ "$sym_count" -lt 100 ]; then
		echo "ERROR: expected >= 100 Cronet C API symbols in $static, found $sym_count" >&2
		exit 1
	fi

	local uflags=()
	local sym
	while IFS= read -r sym; do
		if [ -n "$sym" ]; then
			uflags+=("-Wl,-u,$sym")
		fi
	done < "$sym_list"

	clang -arch "$arch" -dynamiclib \
		"${uflags[@]}" \
		"$static" \
		-Wl,-exported_symbols_list,"$sym_list" \
		-lbsm -lpmenergy -lpmsample -lresolv \
		-framework CoreFoundation -framework CoreGraphics -framework CoreText \
		-framework Foundation -framework Security -framework ApplicationServices \
		-framework AppKit -framework IOKit -framework OpenDirectory \
		-framework CFNetwork -framework CoreServices -framework Network \
		-framework SystemConfiguration -framework UniformTypeIdentifiers \
		-framework CryptoTokenKit -framework LocalAuthentication \
		-install_name "@loader_path/libcronet.dylib" \
		-o "$out_dylib"

	# Sanity check that purego entry points are exported in the linked dylib.
	local exported
	exported=$(nm -gUj "$out_dylib" | grep -E '^_(Cronet_Engine_Create|bidirectional_stream_create)$' | wc -l | tr -d ' ')
	if [ "$exported" -ne 2 ]; then
		echo "ERROR: linked $out_dylib is missing expected Cronet entry points" >&2
		exit 1
	fi
}

if [ -f "$LIB_AMD64" ] && [ -f "$LIB_ARM64" ]; then
	lipo -create "$LIB_AMD64" "$LIB_ARM64" -output "$DEST"
elif [ -f "$STATIC_AMD64" ] && [ -f "$STATIC_ARM64" ]; then
	TMP=$(mktemp -d)
	trap 'rm -rf "$TMP"' EXIT
	link_dylib_from_static x86_64 "$DIR_AMD64" "$TMP/libcronet-amd64.dylib"
	link_dylib_from_static arm64 "$DIR_ARM64" "$TMP/libcronet-arm64.dylib"
	lipo -create "$TMP/libcronet-amd64.dylib" "$TMP/libcronet-arm64.dylib" -output "$DEST"
else
	echo "ERROR: expected libcronet.dylib or libcronet.a in both darwin_amd64 and darwin_arm64 module dirs" >&2
	echo "  amd64 dir: $DIR_AMD64" >&2
	echo "  arm64 dir: $DIR_ARM64" >&2
	exit 1
fi

echo "Created universal libcronet.dylib -> $DEST ($(wc -c < "$DEST" | tr -d ' ') bytes)"
