set -eu

revision=$(bin/pagor-mask -model-revision)
stage=$(mktemp -d "$TMPDIR/model.XXXXXX")
trap 'rm -rf "$stage"' EXIT
dest="$PWD/.work/model-packages/$revision"
model="$stage/payload/models/astrlink-guard"
archive="astrlink-guard-int8-$revision.tar.gz"
mkdir -p "$model" "$stage/check" "$dest"
git init --quiet --bare "$stage/source"
git -C "$stage/source" fetch --quiet --depth=1 https://huggingface.co/QuantumNous/astrlink-guard "$revision"
git -C "$stage/source" archive -o "$stage/notices.tar" "$revision" LICENSE README.md licenses
tar -xf "$stage/notices.tar" -C "$model"
printf '%s\n' "$revision" > "$model/REVISION"
for file in model_int8.onnx model_int8.onnx_data tokenizer.json; do
    cp "$1/$file" "$model/$file"
    chmod 644 "$model/$file"
done
COPYFILE_DISABLE=1 tar -czf "$stage/$archive" -C "$stage/payload" models
tar -xzf "$stage/$archive" -C "$stage/check"
make test-model MODEL_DIR="$stage/check/models/astrlink-guard"
(cd "$stage" && sha256sum "$archive" > SHA256SUMS && sha256sum -c SHA256SUMS)
mv "$stage/$archive" "$stage/SHA256SUMS" "$dest/"
