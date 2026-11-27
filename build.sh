#!/bin/bash
set -euo pipefail

mkdir -p build
rm -rf build/nekovia_*

export CGO_ENABLED=0

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
	goos=${target%/*}
	goarch=${target#*/}
	name=nekovia_${goos}_${goarch}
	binary=build/${name}/nekovia

	if [ "$goos" = "windows" ]; then
		binary=${binary}.exe
	fi

	GOOS=$goos GOARCH=$goarch go build -trimpath -o "$binary" .

	tar -czf "build/${name}.tar.gz" -C "build/${name}" "$(basename "$binary")"
	rm -rf "build/${name}"
done
