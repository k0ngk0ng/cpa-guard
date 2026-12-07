set -eu

case "${VERSION:-}" in
    ""|[!a-zA-Z0-9]*|*[!a-zA-Z0-9._-]*) echo "Set VERSION to the release version" >&2; exit 1 ;;
esac

stage=$(mktemp -d "$TMPDIR/package.XXXXXX")
trap 'rm -rf "$stage"' EXIT
dest="$PWD/.work/packages/$VERSION"
mkdir -p "$stage/pagor-mask/bin" "$stage/output" "$dest"
cp -R README.md NOTICE.md config.example.json examples licenses "$stage/pagor-mask/"
for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$stage/pagor-mask/bin/pagor-mask" ./cmd/pagor-mask
    archive="pagor-mask-$VERSION-linux-$arch.tar.gz"
    COPYFILE_DISABLE=1 tar -czf "$stage/output/$archive" -C "$stage" pagor-mask
done
cd "$stage/output"
sha256sum ./*.tar.gz > SHA256SUMS
sha256sum -c SHA256SUMS
mv ./*.tar.gz SHA256SUMS "$dest/"
